package snapshot_test

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestFleetValidateDeviceUsesStoreIdentity(t *testing.T) {
	root := filepath.Join(t.TempDir(), "absent")
	d := device.Device{ID: "leaf", Mgmt: host, Platform: "h3c", Labels: map[string]string{"view": "east"}}
	inv, _ := device.New([]device.Device{d})
	f := snapshot.NewFleet(root, inv)
	for _, tc := range []struct {
		name, id, addr, platform, view string
		valid                          bool
	}{
		{"canonical address", d.ID, "::ffff:192.0.2.1", d.Platform, "east", true},
		{"other view", d.ID, host.String(), d.Platform, "west", false},
		{"missing view", d.ID, host.String(), d.Platform, "", false},
		{"other ID", "leaf2", host.String(), d.Platform, "east", false},
		{"other platform", d.ID, host.String(), "ios", "east", false},
		{"other address", d.ID, "192.0.2.2", d.Platform, "east", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := device.Device{ID: tc.id, Mgmt: netip.MustParseAddr(tc.addr), Platform: tc.platform, Name: "updated label", Labels: map[string]string{"view": tc.view}}
			if err := f.ValidateDevice(request); (err == nil) != tc.valid {
				t.Fatalf("validation error %v", err)
			}
		})
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validation created storage: %v", err)
	}
}

func TestMergeCommandsPreservesOtherBodiesAndSuccessfulAnswers(t *testing.T) {
	t.Parallel()
	d := device.Device{ID: "leaf", Mgmt: host, Platform: "h3c", Labels: map[string]string{"view": "east"}}
	inv, _ := device.New([]device.Device{d})
	root := t.TempDir()
	fleet := snapshot.NewFleet(root, inv)
	st, err := snapshot.OpenDevice(root, d)
	if err != nil {
		t.Fatal(err)
	}
	old := capture.Capture{Host: host, Outputs: []capture.Output{
		{Command: "selected", Raw: "old", RecordedAt: t0}, {Command: "unrelated", Raw: "original", RecordedAt: t0},
	}}
	if err := st.Save(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(st.Root(), host.String())
	path := filepath.Join(dir, "02-unrelated.txt")
	if err := os.WriteFile(path, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Resume from the last committed generation of an interrupted replacement.
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	now := t0.Add(time.Hour)
	merge := func(reply capture.Output) error {
		return fleet.MergeCommands(t.Context(), capture.Capture{Host: host, Outputs: []capture.Output{reply}})
	}
	if err := merge(capture.Output{Command: "selected", Raw: "current", RecordedAt: now}); err != nil {
		t.Fatal(err)
	}
	selectedPath := filepath.Join(dir, "01-selected.txt")
	current, err := os.Stat(selectedPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, reply := range []capture.Output{
		{Command: "selected", Failure: failure.CodeTimeout, RecordedAt: now.Add(time.Minute)},
		{Command: "selected", Raw: "late older success", RecordedAt: t0},
	} {
		if err := merge(reply); err != nil {
			t.Fatal(err)
		}
	}
	c, ok, err := fleet.LoadCommands(t.Context(), host, []string{"selected"})
	answer, hasAnswer := c.Answer("selected")
	if err != nil || !ok || !hasAnswer || answer.Raw != "current" || !answer.RecordedAt.Equal(now) {
		t.Fatalf("selected answer %+v, %v", answer, err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("unrelated body was replaced: %v", err)
	}
	if kept, err := os.Stat(selectedPath); err != nil || !os.SameFile(current, kept) {
		t.Fatalf("older or failed observation rewrote the winning body: %v", err)
	}
	if _, _, err := st.Load(t.Context(), host); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("full read lost the unrelated integrity error: %v", err)
	}
	if err := merge(capture.Output{Command: "unrelated", Failure: failure.CodeRejected, RecordedAt: now}); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("failed refresh hid the selected integrity error: %v", err)
	}
	if err := merge(capture.Output{Command: "unrelated", Raw: "recovered", RecordedAt: now}); err != nil {
		t.Fatal(err)
	}
	full, err := st.Merge(t.Context(), capture.Capture{Host: host, Outputs: []capture.Output{{Command: "another", Raw: "ok", RecordedAt: now}}})
	recovered, hasAnswer := full.Answer("unrelated")
	if err != nil || !hasAnswer || recovered.Raw != "recovered" || len(full.Outputs) != 3 {
		t.Fatalf("full merge after command recovery: %+v, %v", full, err)
	}
}

func TestMergeCommandsFailureAndConcurrentFullMerge(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	packet := func(cmd, raw string) capture.Capture {
		return capture.Capture{Host: host, Outputs: []capture.Output{{Command: cmd, Raw: raw, RecordedAt: t0}}}
	}
	results := make(chan error, 2)
	go func() { results <- st.MergeCommands(t.Context(), packet("a", "one")) }()
	go func() {
		_, err := st.Merge(t.Context(), packet("b", "two"))
		results <- err
	}()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	// The second sidecar cannot be serialized. The first belongs to the same update.
	invalid := packet("a", "uncommitted")
	invalid.Outputs = append(invalid.Outputs, capture.Output{Command: "c", RecordedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err := st.MergeCommands(t.Context(), invalid); err == nil {
		t.Fatal("invalid sidecar accepted")
	}
	got, ok, err := st.Load(t.Context(), host)
	first, _ := got.Answer("a")
	second, _ := got.Answer("b")
	if err != nil || !ok || len(got.Outputs) != 2 || first.Raw != "one" || second.Raw != "two" {
		t.Fatalf("committed generation %+v: %v", got, err)
	}
}

func TestMergeCommandsReplacesReassignedDevice(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prior := capture.Capture{Host: host, DeviceKey: "retired", Outputs: []capture.Output{{Command: "neighbors", Raw: "old device"}}}
	if err := st.Save(t.Context(), prior); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"routes", "interfaces"} {
		next := capture.Capture{Host: host, DeviceKey: "current", Outputs: []capture.Output{{Command: cmd, Raw: cmd}}}
		if err := st.MergeCommands(t.Context(), next); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := st.Load(t.Context(), host)
	if err != nil || !ok || got.DeviceKey != "current" || len(got.Outputs) != 2 {
		t.Fatalf("reassigned device: %+v, %v", got, err)
	}
	if _, found := got.Output("neighbors"); found {
		t.Fatal("old device output survived reassignment")
	}
}
