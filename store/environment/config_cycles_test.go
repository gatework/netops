package environment_test

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/device"
	env "github.com/gatework/netops/v2/store/environment"
)

// Two confirmations per change, four changes per maintenance cycle. Keep
// the real writer open between cycles to exercise WAL and free-page reuse.
func TestConfigurationCycles(t *testing.T) {
	sizes := []int{5}
	if os.Getenv("GATEWORK_ROTATION_TEST") == "1" {
		sizes = []int{100, 1000}
	}
	for _, size := range sizes {
		t.Run(fmt.Sprint(size), func(t *testing.T) { configurationCycles(t, size) })
	}
}

func configurationCycles(t *testing.T, n int) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "lab.sqlite")
	ctx := t.Context()
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	policy := env.Retention{Modules: []string{"unit"}, ConfigVersions: 3, FullDays: 7, DailyDays: 30}
	anchor := time.Now().UTC().Add(-time.Hour)
	var writeLocks, pruneLocks, saves []time.Duration
	var peakWAL int64
	observe := func(dst *[]time.Duration) func(time.Duration) {
		return func(d time.Duration) { *dst = append(*dst, d) }
	}
	saveCtx := env.ObserveWrites(ctx, observe(&writeLocks))
	pruneCtx := env.ObserveWrites(ctx, observe(&pruneLocks))
	sample := func() {
		f, err := os.Stat(path + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		peakWAL = max(peakWAL, f.Size())
	}
	const rounds = 32
	for i := range rounds {
		stamp := anchor.Add(time.Duration(i) * time.Second)
		c := env.Collection{Module: "unit", ID: fmt.Sprintf("run-%03d", i), Started: stamp, Finished: stamp}
		for j := range n {
			d := device.Device{ID: fmt.Sprintf("leaf-%d", j), Mgmt: netip.AddrFrom4([4]byte{192, 0, byte(j / 256), byte(j % 256)})}
			raw := fmt.Sprintf("name %d version %d\n%s", j, i/2, strings.Repeat("x", 1024))
			c.Devices = append(c.Devices, configFixture(d, stamp, c.ID, raw).Devices[0])
		}
		started := time.Now()
		if err = db.Save(saveCtx, c); err != nil {
			t.Fatal(err)
		}
		saves = append(saves, time.Since(started))
		sample()
		if (i+1)%8 != 0 {
			continue
		}
		maintenance := time.Now()
		pre, err := env.PreviewHistory(ctx, path, "lab", policy, maintenance)
		if err != nil || pre.Candidates != min(i-2, 8) {
			t.Fatalf("round %d preview %+v %v", i, pre, err)
		}
		backup := filepath.Join(dir, fmt.Sprintf("prune-%d.sqlite", i))
		if err = env.Export(ctx, path, backup, true); err != nil {
			t.Fatal(err)
		}
		result, err := env.PruneHistory(pruneCtx, path, "lab", backup, policy, maintenance, pre.Digest)
		if err != nil || result.Removed != pre.Candidates {
			t.Fatal(err, result)
		}
		sample()
		elapsed := time.Since(maintenance)
		if err = env.VerifyHistory(ctx, path, "lab"); err != nil {
			t.Fatal(err)
		}
		post, err := env.PreviewHistory(ctx, path, "lab", policy, maintenance)
		if err != nil || post.Candidates != 0 || post.Collections != 3 || post.Capacity.Versions != 3*n {
			t.Fatal(err, post, post.Capacity)
		}
		got, err := env.ConfigurationVersions(ctx, path, "lab", device.Selector{}, 3)
		if err != nil || len(got) != 3*n {
			t.Fatal(err, len(got))
		}
		for _, v := range got {
			if v.Last.Sub(v.First) != time.Second || v.Last.Before(stamp.Add(-4*time.Second)) || v.Last.After(stamp) {
				t.Fatal("lost change or confirmation", v)
			}
		}
		a := post.Capacity
		t.Logf("rounds=%d removed=%d versions=%d file_B=%d used_B=%d reusable_B=%d body_B=%d wal_high_B=%d maintenance=%s", i+1, result.Removed, len(got), a.DatabaseBytes, a.UsedBytes, a.ReusableBytes, a.BodyBytes, peakWAL, elapsed)
	}
	if len(writeLocks) != rounds || len(pruneLocks) != rounds/8 {
		t.Fatal(len(writeLocks), len(pruneLocks))
	}
	slices.Sort(writeLocks)
	slices.Sort(saves)
	t.Logf("save_p95=%s write_lock_p95=%s write_lock_max=%s prune_lock_max=%s", saves[rounds*95/100], writeLocks[rounds*95/100], slices.Max(writeLocks), slices.Max(pruneLocks))
}
