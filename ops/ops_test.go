package ops_test

import (
	"cmp"
	"context"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/baseline"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/health"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/rollout"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/snapshot"
)

var t0 = time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)

func devices(n int) []device.Device {
	out := make([]device.Device, n)
	for i := range n {
		out[i] = device.Device{ID: "sw" + string(rune('1'+i)), Mgmt: netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)}), Role: "leaf"}
	}
	return out
}

func lab(n int, config ...string) (*fake.Dialer, map[string]*fake.Device) {
	devs := map[string]*fake.Device{}
	for _, d := range devices(n) {
		devs[d.ID] = fake.NewDevice(d.ID, config...)
		devs[d.ID].Answer("show clients", "3 clients")
	}
	f := fake.NewDialer(devs)
	f.Now = func() time.Time { return t0 }
	return f, devs
}

var probes = ops.ProbeTable{"clients": "show clients", "config": fake.ShowConfig}

func TestCollectAndRefresh(t *testing.T) {
	t.Parallel()
	dialer, devs := lab(3, "hostname x")
	devs["sw3"].Unreachable = true
	snaps, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := t0
	clock := func() time.Time { return now }
	dialer.Now = clock
	var seen sync.Map
	rep, err := ops.Collect(t.Context(), ops.CollectRequest{
		Devices: devices(3), Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
		Dialer: dialer, Snapshots: snaps, Now: clock,
		OnCapture: func(_ context.Context, d device.Device, c capture.Capture) error {
			seen.Store(d.ID, len(c.Outputs))
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s := rep.Summary(); s.Counts[batch.StateSucceeded] != 2 || s.Counts[batch.StateFailed] != 1 {
		t.Fatalf("summary %+v", s)
	}
	if n, ok := seen.Load("sw1"); !ok || n != 1 {
		t.Errorf("OnCapture saw %v", n)
	}
	policy := cache.Policy{Mode: cache.ModeAuto, DefaultTTL: 5 * time.Minute, Backoff: 10 * time.Minute}
	now = t0.Add(time.Minute)
	opens := dialer.Opens()
	res, err := ops.Refresh(t.Context(), ops.RefreshRequest{
		Devices: devices(3), Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
		Dialer: dialer, Snapshots: snaps, Policy: policy, Now: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dialer.Opens() != opens {
		t.Error("fresh devices or a backing-off device were contacted")
	}
	if len(res.Captures) != 2 || res.Freshness[2].Skipped != cache.SkipBackoff || res.Freshness[2].Failure == "" {
		t.Errorf("refresh %+v", res.Freshness)
	}
	now = t0.Add(20 * time.Minute)
	res, _ = ops.Refresh(t.Context(), ops.RefreshRequest{
		Devices: devices(3), Dimensions: []evidence.Dimension{"clients"}, Probes: probes,
		Dialer: dialer, Snapshots: snaps, Policy: policy, Now: clock,
	})
	if !res.Freshness[0].Refreshed || len(res.Rounds) != 1 {
		t.Errorf("stale devices not refreshed: %+v", res.Freshness)
	}
	policy.Mode = cache.ModeLive
	devs["sw1"].Unreachable = true
	res, err = ops.Refresh(t.Context(), ops.RefreshRequest{Devices: devices(2), Dimensions: []evidence.Dimension{"clients"}, Probes: probes, Dialer: dialer, Snapshots: snaps, Policy: policy, Now: clock})
	if err == nil || len(res.Captures) != 1 || res.Captures[0].Host != devices(2)[1].Mgmt || res.Freshness[0].Failure == "" {
		t.Fatalf("live data includes cached evidence or lost failure: %+v, %v", res, err)
	}

}

func TestRefreshReportsOnlyScheduledDevices(t *testing.T) {
	t.Parallel()
	dialer, _ := lab(3, "hostname simulated")
	targets := devices(3)
	snaps, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// sw1 is fresh, sw2 needs config and sw3 needs both dimensions.
	for i, cmds := range [][]string{{"show clients", fake.ShowConfig}, {"show clients"}} {
		c := capture.Capture{Host: targets[i].Mgmt, DeviceKey: cache.DeviceKey(targets[i], "")}
		for _, cmd := range cmds {
			c.Outputs = append(c.Outputs, capture.Output{Command: cmd, Raw: "fixture", RecordedAt: t0})
		}
		if err := snaps.Save(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	var plans []int
	var started []string
	req := ops.RefreshRequest{
		Devices: targets, Dimensions: []evidence.Dimension{"clients", "config"}, Probes: probes,
		Dialer: dialer, Snapshots: snaps, Now: func() time.Time { return t0 },
		Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Hour},
		OnPlan: func(n int) { plans = append(plans, n) },
		Events: batch.Events[capture.Capture]{Started: func(d device.Device) {
			if len(plans) != 1 {
				t.Errorf("device started before plan: %s", d.ID)
			}
			started = append(started, d.ID)
		}},
	}
	result, err := ops.Refresh(t.Context(), req)
	slices.Sort(started)
	if err != nil || len(result.Rounds) != 2 || !slices.Equal(plans, []int{2}) || !slices.Equal(started, []string{"sw2", "sw3"}) {
		t.Fatalf("rounds %d, plans %v, starts %v, error %v", len(result.Rounds), plans, started, err)
	}
	plans, started = nil, nil
	if _, err := ops.Refresh(t.Context(), req); err != nil || len(plans) != 0 || len(started) != 0 {
		t.Errorf("fresh cache: plans %v, starts %v, error %v", plans, started, err)
	}
}

func testDialect() config.Dialect {
	return config.Dialect{Name: "test", Comments: []string{"!"}, Terminators: []string{"end"}, Sensitive: []*regexp.Regexp{regexp.MustCompile(`community (\S+)`)}}
}

func TestBackupCompareCompliance(t *testing.T) {
	t.Parallel()
	dialer, devs := lab(2, "hostname sw1", "snmp-server community s3cret RO", "telnet server enable")
	arch, _ := archive.Open(t.TempDir())
	req := ops.BackupRequest{
		Devices: devices(2), Dialer: dialer, Archive: arch,
		Dialect: func(device.Device) config.Dialect { return testDialect() },
		Now:     func() time.Time { return t0 },
	}
	rep, err := ops.Backup(t.Context(), req)
	if err != nil || dialer.Opens() != 2 || len(rep.Results) != 2 || !rep.Results[0].Value.Changed || !rep.Results[1].Value.Changed {
		t.Fatalf("first backup %+v %v", rep.Results, err)
	}
	devs["sw1"].SetConfig("hostname sw1", "snmp-server community n3w RO")
	dialer.Now = func() time.Time { return t0.Add(time.Hour) }
	rep, err = ops.Backup(t.Context(), req)
	if err != nil || len(rep.Results) != 2 || rep.Results[1].Err != nil || rep.Results[1].Value.Changed || dialer.Opens() != 4 {
		t.Fatalf("repeat backup: opens %d, results %+v, err %v", dialer.Opens(), rep.Results, err)
	}
	r := rep.Results[0].Value
	if !r.Changed || r.Previous == nil {
		t.Fatalf("second backup %+v", r)
	}
	before, _ := arch.Get(t.Context(), *r.Previous)
	after, _ := arch.Get(t.Context(), r.Version)
	cmp, err := ops.Compare(t.Context(), before, after, "v1", "v2", testDialect())
	if err != nil {
		t.Fatal(err)
	}
	if !cmp.Changed || strings.Contains(cmp.Unified, "s3cret") || strings.Contains(cmp.Unified, "n3w") || len(cmp.Changes) != 3 {
		t.Errorf("comparison leaked or missed changes:\n%s\n%+v", cmp.Unified, cmp.Changes)
	}
	profile, _ := baseline.Decode([]byte("default:\n  rules:\n    - {id: no-telnet, title: no telnet, forbid: ['^telnet server enable'], severity: high}\n"))
	fs, err := ops.Compliance(t.Context(), devices(1)[0], before, testDialect(), profile)
	if err != nil || len(fs) != 1 || fs[0].Rule != "baseline.no_telnet" {
		t.Errorf("compliance %+v %v", fs, err)
	}
}

type journals struct {
	mu              sync.Mutex
	closePersistErr error
	recs            map[string][]apply.Record
}

func (j *journals) For(p *change.Plan[fake.Config]) apply.Journal {
	return writer{j: j, key: p.Meta().ID + "/" + p.Target().ID}
}

func (j *journals) last(key string) apply.Record {
	j.mu.Lock()
	defer j.mu.Unlock()
	rs := j.recs[key]
	return rs[len(rs)-1]
}

type writer struct {
	j   *journals
	key string
}

func (w writer) Write(ctx context.Context, r apply.Record) error {
	if r.Stage == apply.StageClose && w.j.closePersistErr != nil {
		if _, ok := ctx.Deadline(); !ok {
			return errors.New("missing final journal deadline")
		}
		return w.j.closePersistErr
	}
	w.j.mu.Lock()
	defer w.j.mu.Unlock()
	if w.j.recs == nil {
		w.j.recs = map[string][]apply.Record{}
	}
	w.j.recs[w.key] = append(w.j.recs[w.key], r)
	return nil
}

func plans(t *testing.T, n int, line string, devs map[string]*fake.Device) []*change.Plan[fake.Config] {
	t.Helper()
	var out []*change.Plan[fake.Config]
	for _, d := range devices(n) {
		p, err := fake.NewPlan(change.Meta{ID: "chg", Created: t0, Author: "alice"}, d,
			fake.Config(devs[d.ID].Config()), fake.AddLine{Line: line})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func healthOf(ctx context.Context, s ops.Session, d device.Device) (health.Snapshot, error) {
	c, err := s.Collect(ctx, []string{"show bgp"}, nil)
	if err != nil {
		return health.Snapshot{}, err
	}
	cov, _ := evidence.NewCoverage(map[evidence.Dimension]evidence.Status{"bgp": evidence.StatusComplete})
	var facts []health.Fact
	if o, ok := c.Answer("show bgp"); ok {
		lines, _ := o.Body(ctx, nil)
		for _, l := range lines {
			if k, v, ok := strings.Cut(l.Text, " "); ok {
				facts = append(facts, health.Fact{Dimension: "bgp", Key: k, State: v})
			}
		}
	}
	return health.NewSnapshot(cov, facts), nil
}

func TestDeploy(t *testing.T) {
	t.Parallel()
	base := []string{"hostname sw"}
	tests := []struct {
		name       string
		mode       apply.Mode
		prepare    func(devs map[string]*fake.Device)
		checkpoint bool
		gov        *ops.Governance
		succeeded  bool
		stopped    bool
		check      func(t *testing.T, rep ops.DeployReport, devs map[string]*fake.Device, j *journals)
	}{
		{name: "verified and saved, one session per device", succeeded: true, check: func(t *testing.T, rep ops.DeployReport, devs map[string]*fake.Device, _ *journals) {
			t.Helper()
			for _, d := range devs {
				if !slices.Contains(d.Saved(), "ntp 1") {
					t.Errorf("%s not saved", d.Name)
				}
			}
		}},
		{name: "idempotent re-run", succeeded: true, prepare: func(devs map[string]*fake.Device) {
			devs["sw1"].SetConfig("hostname sw", "ntp 1")
		}, check: func(t *testing.T, rep ops.DeployReport, devs map[string]*fake.Device, _ *journals) {
			t.Helper()
			if len(devs["sw1"].Writes()) != 0 || rep.Waves[0].Outcomes[0].Record.Status != apply.StatusSatisfied {
				t.Error("satisfied device was written")
			}
		}},
		{name: "drift on the canary stops the rollout", stopped: true, prepare: func(devs map[string]*fake.Device) {
			devs["sw1"].SetConfig("hostname changed-out-of-band")
		}, check: func(t *testing.T, rep ops.DeployReport, devs map[string]*fake.Device, _ *journals) {
			t.Helper()
			if len(rep.Pending) != 2 || len(devs["sw2"].Writes()) != 0 {
				t.Errorf("rollout continued: pending %d", len(rep.Pending))
			}
		}},
		{name: "health regression never starts an inverse", stopped: true, prepare: func(devs map[string]*fake.Device) {
			for _, d := range devs {
				d.Answer("show bgp", "192.0.2.254 established")
				d.AfterWrite = func(d *fake.Device) {
					if slices.Contains(d.Config(), "ntp 1") {
						d.Answer("show bgp", "192.0.2.254 idle")
					} else {
						d.Answer("show bgp", "192.0.2.254 established")
					}
				}
			}
		}, check: func(t *testing.T, rep ops.DeployReport, devs map[string]*fake.Device, j *journals) {
			t.Helper()
			o := rep.Waves[0].Outcomes[0]
			if o.RolledBack || o.Health.Pass || !slices.Contains(devs["sw1"].Config(), "ntp 1") || o.Saved {
				t.Errorf("unexpected rollback: %+v config %v", o, devs["sw1"].Config())
			}
			if j.last("chg/sw1").Status != apply.StatusUncertain || len(j.recs["chg-rollback/sw1"]) > 0 {
				t.Error("unexpected recovery")
			}
		}},
		{name: "health regression never restores a checkpoint", checkpoint: true, stopped: true, prepare: func(devs map[string]*fake.Device) {
			for _, d := range devs {
				d.Checkpoints = true
				d.Answer("show bgp", "192.0.2.254 established")
				d.AfterWrite = func(d *fake.Device) { d.Answer("show bgp", "192.0.2.254 idle") }
			}
		}, check: func(t *testing.T, rep ops.DeployReport, devs map[string]*fake.Device, _ *journals) {
			t.Helper()
			o := rep.Waves[0].Outcomes[0]
			if o.RolledBack || o.Checkpoint == "" || !slices.Contains(devs["sw1"].Config(), "ntp 1") {
				t.Errorf("checkpoint rollback %+v", o)
			}
		}},
		{name: "dry run writes nothing", mode: apply.ModeDryRun, succeeded: true, check: func(t *testing.T, rep ops.DeployReport, devs map[string]*fake.Device, _ *journals) {
			t.Helper()
			for _, d := range devs {
				if len(d.Writes()) != 0 || len(d.Saved()) != 0 {
					t.Errorf("%s written in a dry run", d.Name)
				}
			}
		}},
		{name: "governance denial touches nothing", gov: &ops.Governance{
			Policy:  governance.Policy{RequireTicket: true},
			Request: governance.Request{Class: governance.ClassNormal, Now: t0},
		}, check: func(t *testing.T, rep ops.DeployReport, devs map[string]*fake.Device, _ *journals) {
			t.Helper()
			if rep.Gate == nil || rep.Gate.Allowed || len(rep.Waves) != 0 {
				t.Errorf("gate %+v", rep.Gate)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dialer, devs := lab(3, base...)
			for _, d := range devs {
				d.Answer("show bgp", "")
			}
			ps := plans(t, 3, "ntp 1", devs)
			if tc.prepare != nil {
				tc.prepare(devs)
			}
			j := &journals{}
			rep, _ := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
				Plans: ps, Dialer: dialer, Read: fake.Read, Journal: j.For,
				Health: healthOf, HealthPolicy: health.Policy{
					Dimensions: []evidence.Dimension{"bgp"},
					Healthy:    map[evidence.Dimension][]string{"bgp": {"established"}},
				},
				Governance: tc.gov, Strategy: rollout.Strategy{Canary: 1, WaveSize: 2},
				Mode: cmp.Or(tc.mode, apply.ModeExecute), Checkpoint: tc.checkpoint, Save: true,
				Now: func() time.Time { return t0 },
			})
			if rep.Succeeded() != tc.succeeded || rep.Stopped != tc.stopped {
				t.Errorf("succeeded %v stopped %v: %+v", rep.Succeeded(), rep.Stopped, rep)
			}
			if tc.gov == nil && tc.succeeded && dialer.Opens() != 3 {
				t.Errorf("sessions opened = %d, want one per device", dialer.Opens())
			}
			tc.check(t, rep, devs, j)
		})
	}
}

// configDialer hands out sessions that read the configuration themselves.
type configDialer struct {
	text     string
	err      error
	closeErr error
	legacy   map[string]ops.Dialer
}

type configSession struct {
	ops.Session
	d *configDialer
}

func (s configSession) ConfigCapture(context.Context) (string, capture.Capture, error) {
	return s.d.text, capture.Capture{Outputs: []capture.Output{{Command: "config", Raw: s.d.text, RecordedAt: t0}}}, s.d.err
}

func (d *configDialer) CheckCredentials(context.Context, device.Device) error { return nil }

func (d *configDialer) Open(ctx context.Context, target device.Device, fn func(context.Context, ops.Session) error) (error, error) {
	if legacy := d.legacy[target.ID]; legacy != nil {
		return legacy.Open(ctx, target, fn)
	}
	return fn(ctx, configSession{d: d}), d.closeErr
}

// Backup requires the session's own configuration reader, so platform
// guards and completeness checks apply; its refusal fails the backup.
func TestBackupRequiresConfigCapture(t *testing.T) {
	t.Parallel()
	dev := device.Device{ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1"), Platform: "cisco_ios"}.Normalize()
	req := func(d ops.Dialer, a ops.Archive) ops.BackupRequest {
		return ops.BackupRequest{
			Devices: []device.Device{dev}, Dialer: d, Archive: a,
			Dialect: func(device.Device) config.Dialect { return testDialect() },
		}
	}
	a, err := archive.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ops.Backup(t.Context(), req(&configDialer{text: "hostname sw1\n!\nend"}, a))
	if err != nil || len(rep.Results) != 1 || rep.Results[0].Err != nil {
		t.Fatalf("%+v %v", rep, err)
	}
	body, err := a.Get(t.Context(), rep.Results[0].Value.Version)
	if err != nil || body != "hostname sw1\n!\nend\n" {
		t.Fatal("backup changed device text or final newline", err)
	}
	rep, _ = ops.Backup(t.Context(), req(&configDialer{err: failure.New(failure.CodeIncomplete, "x").Because("config_truncated")}, a))
	if len(rep.Results) != 1 || failure.Primary(rep.Results[0].Err) != failure.CodeIncomplete {
		t.Fatalf("truncated: %+v", rep)
	}
}

func TestConfigurationCapabilityIsPerSession(t *testing.T) {
	t.Parallel()
	fallback, _ := lab(2)
	targets := devices(2)
	d := &configDialer{text: "hostname sw1", legacy: map[string]ops.Dialer{targets[1].ID: fallback}}
	a, err := archive.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	req := ops.BackupRequest{Devices: targets, Dialer: d, Archive: a, Dialect: func(device.Device) config.Dialect { return testDialect() }}
	for _, want := range []failure.Code{failure.CodeUnset, failure.CodeClosed} {
		if want == failure.CodeClosed {
			d.closeErr = failure.New(want, "close")
			d.text = "hostname updated"
		}
		b, err := ops.Backup(t.Context(), req)
		if err != nil || len(b.Results) != 2 || failure.Primary(b.Results[0].Err) != want || failure.Primary(b.Results[1].Err) != failure.CodeUnsupported {
			t.Fatalf("backup with optional command: %+v, %v", b.Results, err)
		}
		s, err := ops.CheckSync(t.Context(), ops.CheckSyncRequest{Devices: targets, Dialer: d, Versions: a, Dialect: req.Dialect})
		if err != nil || len(s.Results) != 2 || failure.Primary(s.Results[0].Err) != want || failure.Primary(s.Results[1].Err) != failure.CodeUnsupported {
			t.Fatalf("check sync with optional command: %+v, %v", s.Results, err)
		}
		if want == failure.CodeUnset && s.Results[0].Value.Status != ops.SyncInSync {
			t.Errorf("verified configuration: %+v", s.Results[0])
		}
	}
	if versions, err := a.Versions(t.Context(), cache.DeviceKey(targets[0], "")); err != nil || len(versions) != 1 {
		t.Fatalf("archived after close failure: %+v, %v", versions, err)
	}
}

func TestCurrentRejectedCommandCannotReuseHistoricalAnswer(t *testing.T) {
	t.Parallel()
	dialer, _ := lab(1)
	d := devices(1)[0]
	snaps, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	history := capture.Capture{Host: d.Mgmt, DeviceKey: cache.DeviceKey(d, ""), Outputs: []capture.Output{{Command: "show absent", Raw: "historical", RecordedAt: t0.Add(-time.Hour)}}}
	if err := snaps.Save(t.Context(), history); err != nil {
		t.Fatal(err)
	}
	res, err := ops.Refresh(t.Context(), ops.RefreshRequest{
		Devices: []device.Device{d}, Dimensions: []evidence.Dimension{"clients", "absent"}, Probes: ops.ProbeTable{"clients": "show clients", "absent": "show absent"},
		Dialer: dialer, Snapshots: snaps, Policy: cache.Policy{Mode: cache.ModeLive, DefaultTTL: time.Minute}, Now: func() time.Time { return t0 },
	})
	if failure.Primary(err) != failure.CodeRejected || len(res.Receipts) != 1 || res.Receipts[0].Failure != failure.CodeRejected || len(res.Captures) != 1 {
		t.Fatalf("refresh %v, captures %d", err, len(res.Captures))
	}
	if _, ok := res.Captures[0].Answer("show absent"); ok || res.Freshness[0].Refreshed || res.Freshness[0].Failure != failure.CodeRejected {
		t.Fatalf("rejected command counted as current success: %+v", res.Freshness)
	}
	if _, ok := res.Captures[0].Answer("show clients"); !ok {
		t.Error("lost partial evidence")
	}
	st, _, _ := snaps.Status(t.Context(), d.Mgmt)
	if !st.LastSuccess.IsZero() {
		t.Error("failed batch advanced last success")
	}
	c, _, _ := snaps.Load(t.Context(), d.Mgmt)
	if prev, ok := c.Answer("show absent"); !ok || prev.Raw != "historical" {
		t.Error("lost historical answer")
	}
}

func TestReuseRequiresEveryCommandAndEligibleDimension(t *testing.T) {
	t.Parallel()
	dialer, _ := lab(1, "hostname lab")
	target := devices(1)
	snaps, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plan := ops.CommandSet{"devices": {"show clients", fake.ShowConfig}, "config": {fake.ShowConfig}}
	req := ops.RefreshRequest{Devices: target, Dimensions: []evidence.Dimension{"devices", "config"}, Probes: plan,
		Dialer: dialer, Snapshots: snaps, Policy: cache.Policy{Mode: cache.ModeAuto, DefaultTTL: time.Hour}, Now: func() time.Time { return t0 }}
	for i := range 3 {
		if i == 2 {
			req.Eligible = func(context.Context, device.Device, capture.Capture) (map[evidence.Dimension]bool, error) {
				return map[evidence.Dimension]bool{"config": true}, nil
			}
		}
		res, err := ops.Refresh(t.Context(), req)
		if err != nil || len(res.Receipts) != 1 {
			t.Fatalf("round %d: %v", i, err)
		}
		want := cache.SourceCollected
		if i == 1 {
			want = cache.SourceReused
		}
		receipt := res.Receipts[0]
		if !receipt.Stored || len(receipt.Dimensions[0].Commands) != 2 || receipt.Dimensions[0].Source != want || !receipt.Dimensions[0].Status.Complete() {
			t.Fatalf("round %d: %+v", i, receipt)
		}
	}
	if opens := dialer.Opens(); opens != 2 {
		t.Fatalf("expected 2 actual sessions, got %d", opens)
	}
}

func TestDeployReportsFailedFinalJournal(t *testing.T) {
	t.Parallel()
	dialer, lab := lab(1, "hostname sw")
	ps := plans(t, 1, "ntp 1", lab)
	j := &journals{closePersistErr: errors.New("journal unavailable")}
	dialer.CloseErr = failure.New(failure.CodeClosed, "logout")
	req := ops.DeployRequest[fake.Config]{Mode: apply.ModeExecute, Plans: ps, Dialer: dialer, Read: fake.Read, Journal: j.For, Now: func() time.Time { return t0 }}
	rep, err := deployForTest(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	o := rep.Waves[0].Outcomes[0]
	if o.Record.Status != apply.StatusUncertain || !o.Record.Unconfirmed || !slices.Contains(o.Codes, failure.CodeStorage) || j.last("chg/sw1").Status != apply.StatusExecuting {
		t.Fatalf("deploy: %+v", o)
	}
	if _, err := ops.NewRollback(change.Meta{ID: "undo", Created: t0, Author: "operator"}, ps[0], o.Record, ops.RestoreScript); !errors.Is(err, apply.ErrProtocol) {
		t.Fatalf("unconfirmed receipt admitted: %v", err)
	}
}
