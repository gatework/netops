package patrol

import (
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/operator"
	store "github.com/gatework/netops/v2/store/environment"
)

func TestRegularEvidenceSelection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	layout := bootstrap.Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": t.TempDir()}}
	c := store.CollectionRef{Environment: "lab", Module: "fabric"}
	dir := layout.Paths(c.Environment).Jobs()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := store.Path(layout.DatabaseTarget(c.Environment), c.Environment)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenWriter(ctx, path, c.Environment)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	q := Query{Module: c.Module, Environment: c.Environment, Layout: layout, Path: path, Now: time.Now().UTC()}
	local := &bootstrap.ModuleSchedule{Enabled: true, All: true}
	q.Profile = &bootstrap.Environment{Name: "lab"}
	q.Profile.Collect.Modules = map[string]bootstrap.CollectionDefaults{"fabric": {Schedule: local}}
	scope := string(ScheduleScope("lab", "fabric", local))
	save := func(id string, delta int, regular bool) {
		at := q.Now.Add(-time.Duration(delta) * time.Minute)
		d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.1"), Platform: "nxos"}
		o := capture.Output{Command: "show member", RecordedAt: at, Raw: "answer"}
		cmd := cache.CommandReceipt{Command: o.Command, ObservedAt: at, Source: cache.SourceCollected, Digest: o.Digest()}
		dim := cache.DimensionReceipt{Dimension: "member", Status: evidence.StatusComplete, Source: cmd.Source, ObservedAt: at, Commands: []cache.CommandReceipt{cmd}}
		receipt := cache.Receipt{Device: d, Stored: true, Source: cmd.Source, Dimensions: []cache.DimensionReceipt{dim}}
		m, err := store.AttestedMember(receipt, capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{o}})
		if err != nil {
			t.Fatal(err)
		}
		r := Round{Environment: "lab", Job: "fabric.runtime", Collection: id, Scope: scope, At: at.Add(-time.Second), Finished: at.Add(time.Second), State: "completed"}
		if err = db.Save(ctx, store.Collection{ID: id, Module: "fabric", Started: r.At, Finished: r.Finished, Devices: []store.Member{m}}); err != nil {
			t.Fatal(err)
		}
		if !regular {
			return
		}
		if err = r.Confirm(ctx, path); err != nil || r.State != "completed" || r.Members != 1 || len(r.Dimensions) != 1 {
			t.Fatalf("confirmation %+v %v", r, err)
		}
		if err = Record(ctx, dir, r); err != nil {
			t.Fatal(err)
		}
	}
	save("one", 10, true)
	save("two", 5, true)
	save("manual", 3, false)
	for _, job := range []string{"fabric.runtime", "fabric.fast"} {
		if err = Record(ctx, dir, Round{Environment: "lab", Job: job, At: q.Now.Add(-time.Minute), State: "failed", Scope: scope}); err != nil {
			t.Fatal(err)
		}
	}
	pair, gaps := scheduled(ctx, q)
	if !pair.Scheduled || pair.Before != "one" || pair.After != "two" || !slices.Contains(gaps, "last_round_incomplete") || !slices.Contains(gaps, "incomplete_fast") {
		t.Fatal(pair.Before, pair.After, gaps)
	}
	restricted := operator.Operation{}.WithDeviceAuthorization(ctx, func(string, device.Device) bool { return false })
	if p, g := scheduled(restricted, q); p.Scheduled || len(g) > 0 {
		t.Fatal("revealed restricted receipts", g)
	}
	local.All = false
	local.Select = []string{"site=other"}
	if p, g := scheduled(ctx, q); p.Scheduled || !slices.Contains(g, "scope_changed") {
		t.Fatal("compared old scope", g)
	}
}
