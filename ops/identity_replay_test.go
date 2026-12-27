package ops_test

import (
	"context"
	"testing"
	"time"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/snapshot"
)

// A device-wide attempt cannot give earlier unbound outputs a session identity.
func TestReuseNeverBorrowsAnotherIdentity(t *testing.T) {
	t.Parallel()
	dev := devices(1)[0]
	dev.Platform = "h3c"
	st, err := snapshot.OpenDevice(t.TempDir(), dev)
	if err != nil {
		t.Fatal(err)
	}
	p := ops.ProbeTable{"clients": "show clients", "aps": "show aps"}
	for i, dim := range []evidence.Dimension{"clients", "aps"} {
		at := t0.Add(time.Duration(i) * time.Second)
		c := capture.Capture{Host: dev.Mgmt, Outputs: []capture.Output{{Command: p[dim], RecordedAt: at, Raw: "ok"}}}
		if _, _, err := st.MergeReport(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		rc := ops.Receipt(dev, p, []evidence.Dimension{dim}, c, cache.SourceCollected, nil)
		rc.Identity = []cache.IdentityStatus{cache.IdentityMismatch, cache.IdentityMatched}[i]
		if err := st.SetStatus(t.Context(), dev.Mgmt, cache.Status{LastAttempt: at, Receipt: &rc}); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []cache.Mode{cache.ModeOffline, cache.ModeAuto} {
		dial, _ := lab(1)
		result, err := ops.Refresh(t.Context(), ops.RefreshRequest{Devices: []device.Device{dev}, Dimensions: []evidence.Dimension{"clients"}, Probes: p, Snapshots: st, RequireIdentity: true, Dialer: dial, Policy: cache.Policy{Mode: mode, DefaultTTL: time.Minute}, Now: func() time.Time { return t0.Add(2 * time.Second) }})
		if err != nil || len(result.Rounds) != 0 || len(result.Receipts) != 1 || result.Receipts[0].Identity != cache.IdentityUnavailable {
			t.Errorf("%s borrowed another command's identity: %+v %v", mode, result.Receipts, err)
		}
	}
}

type identityPeer struct {
	identity cache.IdentityStatus
	now      time.Time
	calls    int
}

func (s *identityPeer) Identity() cache.IdentityStatus                        { return s.identity }
func (s *identityPeer) CheckCredentials(context.Context, device.Device) error { return nil }
func (s *identityPeer) Open(ctx context.Context, _ device.Device, fn func(context.Context, ops.Session) error) (error, error) {
	return fn(ctx, s), nil
}
func (s *identityPeer) Collect(_ context.Context, commands []string, _ *budget.Budget) (capture.Capture, error) {
	s.calls++
	var c capture.Capture
	for _, cmd := range commands {
		// A custom session cannot override its inventory check with a payload field.
		c.Outputs = append(c.Outputs, capture.Output{Command: cmd, Raw: "observed", RecordedAt: s.now, Identity: cache.IdentityMatched, CollectionID: "untrusted"})
	}
	return c, nil
}

func TestSelectedObservationIdentity(t *testing.T) {
	t.Parallel()
	for _, first := range []cache.IdentityStatus{cache.IdentityMismatch, cache.IdentityMatched, cache.IdentityUnavailable} {
		t.Run(string(first), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			d := devices(1)[0]
			d.Platform, d.Labels = "switch", map[string]string{"view": "A"}
			st, err := snapshot.OpenDevice(t.TempDir(), d)
			if err != nil {
				t.Fatal(err)
			}
			session := &identityPeer{identity: first, now: t0}
			q := ops.RefreshRequest{Devices: []device.Device{d}, Dialer: session, Snapshots: st, Probes: ops.ProbeTable{"clients": "show clients", "aps": "show aps"}, RequireIdentity: true,
				Policy: cache.Policy{DefaultTTL: time.Minute}, Now: func() time.Time { return session.now }}
			refresh := func(mode cache.Mode, expected cache.IdentityStatus, calls int, dims ...evidence.Dimension) cache.Receipt {
				t.Helper()
				q.Policy.Mode, q.Dimensions = mode, dims
				result, err := ops.Refresh(ctx, q)
				if err != nil || len(result.Receipts) != 1 || result.Receipts[0].Identity != expected || session.calls != calls {
					t.Fatalf("%s %v: expected %s after %d calls, got %+v calls=%d err=%v", mode, dims, expected, calls, result.Receipts, session.calls, err)
				}
				return result.Receipts[0]
			}
			a := refresh(cache.ModeLive, first, 1, "clients").Dimensions[0].Commands[0]
			session.now = t0.Add(time.Second)
			session.identity = cache.IdentityMatched
			combined := first
			if first == cache.IdentityMatched {
				session.identity, combined = cache.IdentityMismatch, cache.IdentityMismatch
			}
			mix := refresh(cache.ModeAuto, combined, 2, "clients", "aps")
			cached, live := mix.Dimensions[0].Commands[0], mix.Dimensions[1].Commands[0]
			if cached.Source != cache.SourceReused || live.Source != cache.SourceCollected || cached.Identity != first || live.Identity != session.identity ||
				cached.CollectionID == "" || cached.CollectionID == "untrusted" || cached.CollectionID != a.CollectionID || cached.CollectionID == live.CollectionID {
				t.Fatalf("mixed: %+v", mix)
			}
			for _, mode := range []cache.Mode{cache.ModeOffline, cache.ModeAuto} {
				refresh(mode, first, 2, "clients")
				refresh(mode, session.identity, 2, "aps")
				refresh(mode, combined, 2, "aps", "clients")
			}
			other := d.Clone()
			other.Labels["view"] = "B"
			q.Devices, q.Policy.Mode = []device.Device{other}, cache.ModeOffline
			result, _ := ops.Refresh(ctx, q)
			if len(result.Captures) != 0 || session.calls != 2 || len(result.Receipts) != 0 && result.Receipts[0].Identity == cache.IdentityMatched {
				t.Fatalf("another view borrowed observations: %+v", result)
			}
		})
	}
}

func TestProbeRoundsAndProofMultiplicity(t *testing.T) {
	t.Parallel()
	d := devices(1)[0]
	session := &identityPeer{identity: cache.IdentityMatched, now: t0}
	p := ops.CommandSet{"clients": {"show shared", "show shared"}, "aps": {"show shared"}}
	plan := []ops.ProbeStage{{Dimension: "clients", Commands: p["clients"]}, {Dimension: "aps", Commands: p["aps"]}}
	var proofs []cache.CommandReceipt
	for i := range 2 {
		session.now = t0.Add(time.Duration(i) * time.Second)
		c, err := ops.RunProbes(t.Context(), session, d, plan)
		if err != nil || len(c.Outputs) != 1 || session.calls != i+1 {
			t.Fatalf("round %d: %+v %v", i, c, err)
		}
		rc := ops.Receipt(d, p, []evidence.Dimension{"clients", "aps"}, c, cache.SourceCollected, nil)
		proof := rc.Dimensions[0].Commands[0]
		alignment, err := cache.AlignCommands(rc, []cache.CommandReceipt{proof})
		if err != nil || alignment.Positions[0][0] != 1 || alignment.Positions[1][0] != 1 || len(alignment.Positions[0]) != 1 {
			t.Fatalf("expected a shared command: %+v %v", alignment, err)
		}
		proofs = append(proofs, proof)
	}
	if proofs[0].CollectionID == "" || proofs[0].CollectionID == proofs[1].CollectionID || !proofs[0].ObservedAt.Before(proofs[1].ObservedAt) {
		t.Fatalf("lost physical identity: %+v", proofs)
	}
	multi := cache.Receipt{Dimensions: []cache.DimensionReceipt{cache.SummarizeCommands("clients", proofs)}}
	if _, err := cache.AlignCommands(multi, proofs); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]cache.CommandReceipt{proofs[:1], {proofs[1], proofs[0]}, {proofs[0], proofs[0]}} {
		if _, err := cache.AlignCommands(multi, bad); err == nil {
			t.Fatalf("accepted missing/reordered observation: %+v", bad)
		}
	}
	partial := proofs[1]
	partial.Failure = failure.CodeTimeout
	r := cache.SummarizeCommands("clients", []cache.CommandReceipt{proofs[0], partial})
	if r.Identity != cache.IdentityUnavailable || r.Status != evidence.StatusPartial {
		t.Fatalf("partial collection: %+v", r)
	}
}
