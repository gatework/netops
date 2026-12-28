package collection_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/collection"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/snapshot"
)

type dialer struct {
	session  ops.Session
	opens    int
	closeErr error
}

func (*dialer) CheckCredentials(context.Context, device.Device) error {
	panic("credential checks must be deferred to Open")
}

func (d *dialer) Open(ctx context.Context, _ device.Device, fn func(context.Context, ops.Session) error) (error, error) {
	d.opens++
	return fn(ctx, d.session), d.closeErr
}

type configSession struct {
	ops.Session
	raw capture.Capture
	err error
}

func (s *configSession) ConfigCapture(context.Context) (string, capture.Capture, error) {
	return "verified", s.raw, s.err
}

func openSource(t *testing.T, dialer ops.Dialer, options ...collection.Option) (*collection.Configurations, device.Device, string) {
	t.Helper()
	root := t.TempDir()
	profile := bootstrap.Environment{
		Inventory: "testdata/devices.yml",
		CacheDir:  filepath.Join(root, "cache"),
		ConfigTTL: time.Hour,
	}
	c, err := collection.OpenConfigurationsWithOptions(t.Context(), bootstrap.Env{Home: root}, profile, dialer, options...)
	if err != nil {
		t.Fatal(err)
	}
	return c, c.Inventory().All()[0], profile.CacheDir
}

func TestReadDefersDialUntilRefresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := &configSession{}
	port := &dialer{session: s}
	c, d, root := openSource(t, port)
	wrong := d.Clone()
	wrong.Labels["view"] = "elsewhere"
	if _, err := c.Read(ctx, wrong, cache.ModeLive); failure.Primary(err) != failure.CodeInvalid {
		t.Fatalf("wrong view: %v", err)
	}
	if _, err := c.Read(ctx, d, cache.ModeOffline); !errors.Is(err, archive.ErrNotFound) {
		t.Fatalf("missing offline observation: %v", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) || port.opens != 0 {
		t.Fatalf("unexpected cache or device access: stat=%v opens=%d", err, port.opens)
	}
	at := time.Now().UTC().Add(-time.Minute)
	s.raw = capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "config", Raw: "response", RecordedAt: at}}}
	for _, want := range []cache.Source{cache.SourceCollected, cache.SourceReused} {
		obs, err := c.Read(ctx, d, cache.ModeAuto)
		if err != nil || obs.Text != "verified" || !obs.RecordedAt.Equal(at) || obs.Receipt == nil || obs.Receipt.Source != want || port.opens != 1 {
			t.Fatalf("expected %s with one session, opens=%d receipt=%+v err=%v", want, port.opens, obs.Receipt, err)
		}
	}
}

func TestReadRequiresConfigCapturer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		port ops.Dialer
		want failure.Code
	}{
		{"no dialer", nil, failure.CodeInvalid},
		{"no capture capability", &dialer{session: struct{ ops.Session }{}}, failure.CodeUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, d, _ := openSource(t, tc.port)
			obs, err := c.Read(t.Context(), d, cache.ModeLive)
			if failure.Primary(err) != tc.want || obs.Text != "" || obs.Receipt == nil || obs.Receipt.Stored {
				t.Fatalf("unverified configuration: receipt=%+v err=%v", obs.Receipt, err)
			}
		})
	}
}

func TestReadAnnotatedSeparatesCloseAndReadErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := &configSession{raw: capture.Capture{Outputs: []capture.Output{{Command: "config", Raw: "response", RecordedAt: time.Now()}}}}
	closeErr := failure.New(failure.CodeClosed, "close")
	port := &dialer{session: s, closeErr: closeErr}
	c, d, _ := openSource(t, port)
	obs, err := c.ReadAnnotated(ctx, d, func(_ context.Context, session ops.Session, text string) (string, error) {
		if session != s {
			t.Fatal("annotation used a different session")
		}
		return text + " and annotated", nil
	})
	if !errors.Is(err, closeErr) || obs.Text != "verified and annotated" || obs.Receipt == nil || obs.Receipt.CloseFailure != failure.CodeClosed || !obs.Receipt.Stored {
		t.Fatalf("close failure lost the observation: receipt=%+v err=%v", obs.Receipt, err)
	}
	port.closeErr = nil
	annotateErr := failure.New(failure.CodeRejected, "annotation")
	bad, err := c.ReadAnnotated(ctx, d, func(context.Context, ops.Session, string) (string, error) {
		return "unusable", annotateErr
	})
	if !errors.Is(err, annotateErr) || bad.Text != "" {
		t.Fatalf("annotation failure accepted: %v", err)
	}
	offline, err := c.Read(ctx, d, cache.ModeOffline)
	if err != nil || obs.Digest != offline.Digest || port.opens != 2 {
		t.Fatalf("previous annotation lost: opens=%d err=%v", port.opens, err)
	}
}

func TestCollectKeepsVerifiedEvidenceWhenProbeFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := &configSession{}
	port := &dialer{session: s}
	c, d, root := openSource(t, port)
	at := time.Now().UTC().Add(-time.Minute)
	s.raw = capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "config", Raw: "response", RecordedAt: at}}}
	probeErr := failure.New(failure.CodeRejected, "probe")
	out, err := c.Collect(ctx, d, func(_ context.Context, session ops.Session, text string) (capture.Capture, error) {
		if session != s || text != "verified" {
			t.Fatal("probe did not receive the verified configuration on the same session")
		}
		return capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "runtime", RecordedAt: time.Now().UTC(), Failure: failure.CodeRejected}}}, probeErr
	})
	if !errors.Is(err, probeErr) || len(out.Outputs) != 2 || out.Outputs[1].Failure != failure.CodeRejected || out.Outputs[0].CollectionID == "" || out.Outputs[0].Identity != cache.IdentityUnavailable {
		t.Fatalf("partial runtime observation: outputs=%d err=%v", len(out.Outputs), err)
	}
	s.err = failure.New(failure.CodeIncomplete, "config")
	s.raw.Outputs = []capture.Output{{Command: "config", Failure: failure.CodeIncomplete, RecordedAt: time.Now().UTC()}}
	if _, err := c.Collect(ctx, d, func(context.Context, ops.Session, string) (capture.Capture, error) {
		t.Fatal("probe followed a failed configuration read")
		return capture.Capture{}, nil
	}); !errors.Is(err, s.err) {
		t.Fatalf("configuration failure lost: %v", err)
	}
	raw, found, err := snapshot.NewFleet(root, c.Inventory()).Load(ctx, d.Mgmt)
	config, ok := raw.Answer("config")
	probe, seen := raw.Output("runtime")
	if err != nil || !found || !ok || config.Raw != "response" || config.CollectionID != out.Outputs[0].CollectionID || config.Identity != cache.IdentityUnavailable || !seen || probe.Failure != failure.CodeRejected {
		t.Fatalf("missing stored evidence: config=%t probe=%t err=%v", ok, seen, err)
	}
	obs, err := c.Read(ctx, d, cache.ModeOffline)
	if err != nil || obs.Text != "verified" || !obs.RecordedAt.Equal(at) || port.opens != 2 {
		t.Fatalf("expected prior verified configuration: opens=%d err=%v", port.opens, err)
	}
}

func TestCollectRejectsConflictingEvidenceIdentity(t *testing.T) {
	t.Parallel()
	s := &configSession{}
	c, d, root := openSource(t, &dialer{session: s})
	ctx := t.Context()
	s.raw = capture.Capture{Host: netip.MustParseAddr("192.0.2.2"), Outputs: []capture.Output{{Command: "config", Raw: "response", RecordedAt: time.Now().UTC()}}}
	out, err := c.Collect(ctx, d, nil)
	if failure.Primary(err) != failure.CodeProtocol || !out.Empty() {
		t.Fatalf("accepted a configuration from another host: %v", err)
	}
	if _, err := c.Read(ctx, d, cache.ModeOffline); !errors.Is(err, archive.ErrNotFound) {
		t.Fatalf("foreign configuration archived: %v", err)
	}
	s.raw.Host = d.Mgmt
	out, err = c.Collect(ctx, d, func(context.Context, ops.Session, string) (capture.Capture, error) {
		return capture.Capture{Host: d.Mgmt, DeviceKey: cache.DeviceKey(d, "other"), Outputs: []capture.Output{{Command: "runtime", RecordedAt: time.Now().UTC()}}}, nil
	})
	if failure.Primary(err) != failure.CodeProtocol || len(out.Outputs) != 1 || out.Outputs[0].Command != "config" {
		t.Fatalf("mixed evidence from different views: outputs=%d err=%v", len(out.Outputs), err)
	}
	stored, ok, err := snapshot.NewFleet(root, c.Inventory()).Load(ctx, d.Mgmt)
	if err != nil || !ok || len(stored.Outputs) != 1 || stored.Outputs[0].Command != "config" {
		t.Fatalf("unexpected command evidence on disk: outputs=%d err=%v", len(stored.Outputs), err)
	}
}

type witnessedSession struct {
	*configSession
	identity cache.IdentityStatus
}

func (s *witnessedSession) Identity() cache.IdentityStatus { return s.identity }

func TestCollectRefusesIdentityDriftAndPreservesLastSuccess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := &witnessedSession{configSession: &configSession{}, identity: cache.IdentityMatched}
	c, d, root := openSource(t, &dialer{session: s}, collection.RequireIdentity())
	at := time.Now().UTC().Add(-time.Minute)
	s.raw = capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "config", Raw: "trusted", RecordedAt: at}}}
	good, err := c.Collect(ctx, d, nil)
	if err != nil || len(good.Outputs) != 1 {
		t.Fatalf("initial collection: %v", err)
	}
	id := good.Outputs[0].CollectionID
	obs, err := c.Read(ctx, d, cache.ModeOffline)
	if err != nil || !obs.Reusable(time.Now(), time.Hour) || obs.Proof().CollectionID != id {
		t.Fatalf("missing witness: %v", err)
	}
	for _, tc := range []struct {
		session, command, want cache.IdentityStatus
		code                   failure.Code
	}{
		{cache.IdentityUnavailable, "", cache.IdentityUnavailable, failure.CodeIncomplete},
		{cache.IdentityMismatch, "", cache.IdentityMismatch, failure.CodeDrifted},
		{cache.IdentityMatched, cache.IdentityMismatch, cache.IdentityMismatch, failure.CodeDrifted},
	} {
		s.identity = tc.session
		s.raw.Outputs[0] = capture.Output{Identity: tc.command, Command: "config", Raw: "rejected", RecordedAt: time.Now().UTC()}
		bad, err := c.Collect(ctx, d, func(context.Context, ops.Session, string) (capture.Capture, error) {
			t.Fatal("probe ran on unverified device")
			return capture.Capture{}, nil
		})
		if failure.Primary(err) != tc.code || !bad.Empty() {
			t.Fatalf("rejected acquisition: %v", err)
		}
		obs, err = c.Read(ctx, d, cache.ModeOffline)
		if err != nil || obs.Proof() == nil || obs.Proof().CollectionID != id || obs.Reusable(time.Now(), time.Hour) || obs.Attempt == nil || obs.Attempt.Failure != tc.code || obs.Attempt.Receipt.Identity != tc.want {
			t.Fatalf("lost original proof or adverse attempt: %+v, %v", obs, err)
		}
		disk, found, err := snapshot.NewFleet(root, c.Inventory()).Load(ctx, d.Mgmt)
		if err != nil || !found || len(disk.Outputs) != 1 || disk.Outputs[0].Raw != "trusted" || disk.Outputs[0].CollectionID != id {
			t.Fatalf("accepted rejected runtime: %v", err)
		}
	}
}

func TestCollectDoesNotCommitAfterSupplementaryIdentityMismatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := &witnessedSession{configSession: &configSession{}, identity: cache.IdentityMatched}
	c, d, root := openSource(t, &dialer{session: s}, collection.RequireIdentity())
	s.raw = capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "config", Raw: "body", RecordedAt: time.Now().UTC()}}}
	out, err := c.Collect(ctx, d, func(context.Context, ops.Session, string) (capture.Capture, error) {
		return capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "extra", Raw: "response", Identity: cache.IdentityMismatch, RecordedAt: time.Now().UTC()}}}, nil
	})
	if failure.Primary(err) != failure.CodeDrifted || !out.Empty() {
		t.Fatalf("accepted mismatched probe: %v", err)
	}
	if _, found, err := snapshot.NewFleet(root, c.Inventory()).Load(ctx, d.Mgmt); err != nil || found {
		t.Fatalf("published runtime: %v", err)
	}
	obs, err := c.Read(ctx, d, cache.ModeOffline)
	if !errors.Is(err, archive.ErrNotFound) || obs.Attempt == nil || obs.Attempt.Receipt.Identity != cache.IdentityMismatch {
		t.Fatalf("configuration published or missing attempt: %+v, %v", obs, err)
	}
}

func TestReadWithinHonorsConfigurationTTL(t *testing.T) {
	t.Parallel()
	profile := bootstrap.Environment{Inventory: "testdata/devices.yml", CacheDir: filepath.Join(t.TempDir(), "cache"), ConfigTTL: time.Nanosecond}
	dial := &blockedDialer{ready: make(chan struct{}), release: make(chan struct{})}
	close(dial.release)
	src, err := collection.OpenConfigurationsWithOptions(t.Context(), bootstrap.Env{Home: t.TempDir()}, profile, dial, collection.RequireIdentity())
	if err != nil {
		t.Fatal(err)
	}
	d := src.Inventory().All()[0]
	for range 2 {
		if _, err := src.ReadWithin(t.Context(), d, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if got := dial.dials.Load(); got != 2 {
		t.Errorf("expired configuration was reused: %d reads, want 2", got)
	}
}
