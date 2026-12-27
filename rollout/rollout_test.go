package rollout_test

import (
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"testing"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/rollout"
)

func devs() []device.Device {
	mk := func(id, ip, role, pair string) device.Device {
		return device.Device{ID: id, Mgmt: netip.MustParseAddr(ip), Role: role, Labels: map[string]string{"pair": pair}}
	}
	return []device.Device{
		mk("core1", "192.0.2.1", "core", "c"), mk("core2", "192.0.2.2", "core", "c"),
		mk("acc1", "192.0.2.11", "access", "a1"), mk("acc2", "192.0.2.12", "access", "a1"),
		mk("acc3", "192.0.2.13", "access", ""), mk("acc4", "192.0.2.14", "access", ""),
	}
}

func TestSchedule(t *testing.T) {
	t.Parallel()
	waves, err := rollout.Schedule(devs(), rollout.Strategy{
		Canary: 1, WaveSize: 3, Tiers: []string{"access", "core"},
		AntiAffinity: func(d device.Device) string { return d.Labels["pair"] },
	})
	if err != nil {
		t.Fatal(err)
	}
	var got [][]string
	for _, w := range waves {
		var ids []string
		for _, d := range w.Devices {
			ids = append(ids, d.ID)
		}
		got = append(got, ids)
	}
	want := fmt.Sprint([][]string{{"acc1"}, {"acc2", "acc3", "acc4"}, {"core1"}, {"core2"}})
	if fmt.Sprint(got) != want {
		t.Errorf("waves %v, want %v", got, want)
	}
}

func TestScheduleCanaryRespectsWaveConstraints(t *testing.T) {
	t.Parallel()
	ds := devs()
	for i := range ds {
		ds[i].Site = "east"
	}
	ds[5].Site = "west"
	for size := 1; size <= len(ds); size++ {
		for count := 0; count <= len(ds)+1; count++ {
			t.Run(fmt.Sprintf("size=%d/canary=%d", size, count), func(t *testing.T) {
				t.Parallel()
				s := rollout.Strategy{
					WaveSize: size, Canary: count,
					Partition:    func(d device.Device) string { return d.Site },
					AntiAffinity: func(d device.Device) string { return d.Labels["pair"] },
				}
				waves, err := rollout.Schedule(ds, s)
				if err != nil {
					t.Fatal(err)
				}
				reversed := slices.Clone(ds)
				slices.Reverse(reversed)
				if again, err := rollout.Schedule(reversed, s); err != nil || !reflect.DeepEqual(again, waves) {
					t.Fatalf("unstable schedule: %v, %v, %v", waves, again, err)
				}
				checkWaves(t, ds, waves, s)
			})
		}
	}
}

func checkWaves(t *testing.T, ds []device.Device, waves []rollout.Wave, s rollout.Strategy) {
	t.Helper()
	left := min(len(ds), s.Canary)
	seen := make(map[string]bool, len(ds))
	for i, w := range waves {
		if w.Index != i+1 || len(w.Devices) == 0 || len(w.Devices) > s.WaveSize {
			t.Fatalf("wave index or capacity: %+v", w)
		}
		if (left > 0) != (w.Label == "canary") {
			t.Fatalf("expected %d remaining canaries: %+v", left, w)
		}
		if w.Label == "canary" {
			left -= len(w.Devices)
		}
		pairs := map[string]bool{}
		for _, d := range w.Devices {
			pair := s.AntiAffinity(d)
			if seen[d.ID] || pair != "" && pairs[pair] || d.Role != w.Devices[0].Role || d.Site != w.Devices[0].Site {
				t.Fatalf("duplicate, affinity, role or site violation: %+v", w)
			}
			seen[d.ID], pairs[pair] = true, true
		}
	}
	if left != 0 || len(seen) != len(ds) {
		t.Fatalf("canaries left %d, scheduled %d of %d", left, len(seen), len(ds))
	}
}

func TestScheduleOwnsWaveSlices(t *testing.T) {
	t.Parallel()
	for _, affinity := range []func(device.Device) string{nil, func(d device.Device) string { return d.Labels["pair"] }} {
		ds := devs()
		waves, err := rollout.Schedule(ds, rollout.Strategy{WaveSize: 1, AntiAffinity: affinity})
		if err != nil {
			t.Fatal(err)
		}
		second := waves[1].Devices[0].ID
		waves[0].Devices[0].ID = "edited"
		waves[0].Devices[0].Labels["pair"] = "edited"
		waves[0].Devices = append(waves[0].Devices, device.Device{ID: "extra"})
		if waves[1].Devices[0].ID != second || !reflect.DeepEqual(ds, devs()) {
			t.Fatal("editing or extending a wave changed a peer or the input slice")
		}
	}
}

func TestTracker(t *testing.T) {
	t.Parallel()
	tr := rollout.NewTracker(rollout.Strategy{MaxFailures: 1})
	if !tr.Finish(1) || tr.Finish(1) || !tr.Stopped() {
		t.Error("failure budget not applied")
	}
}

func ExampleSchedule() {
	waves, _ := rollout.Schedule(devs()[:2], rollout.Strategy{AntiAffinity: func(d device.Device) string { return d.Labels["pair"] }})
	for _, w := range waves {
		fmt.Println(w.Index, w.Label, len(w.Devices))
	}
	// Output:
	// 1 core 1
	// 2 core 1
}
