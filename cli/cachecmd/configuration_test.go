package cachecmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/cli/cachecmd"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/snapshot"
)

type configRow struct {
	Configuration *archive.Head `json:"configuration"`
	Refresh       *cache.Status `json:"configuration_attempt"`
	Runtime       *cache.Status `json:"attempt"`
	RecordedAt    time.Time     `json:"recorded_at"`
}

func statusOutput(t *testing.T, s cachecmd.Scope, structured bool) string {
	t.Helper()
	cmd := &cobra.Command{Use: "status"}
	cmd.Flags().Bool("json", structured, "")
	cmd.SetContext(t.Context())
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := s.Status(cmd); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "private-marker") {
		t.Fatal("private refresh or profile detail exposed")
	}
	return out.String()
}

func TestConfigurationRefreshLifecycle(t *testing.T) {
	ctx := t.Context()
	d := device.Device{ID: "router", Mgmt: netip.MustParseAddr("192.0.2.2"), Platform: "test", Labels: map[string]string{"view": "private-marker"}}
	inv, _ := device.New([]device.Device{d})
	scope := cachecmd.Scope{Profile: bootstrap.Environment{Name: "example", CacheDir: t.TempDir(), EnvFile: "private-marker"}, Members: inv}
	root := filepath.Join(scope.Profile.CacheDir, "configurations")
	a, err := archive.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a distinct runtime failure to detect accidental mixing of histories.
	runtime := cache.Status{LastAttempt: time.Now().UTC(), Failure: failure.CodeBusy}
	if err := snapshot.NewFleet(scope.Profile.CacheDir, inv).SetStatus(ctx, d.Mgmt, runtime); err != nil {
		t.Fatal(err)
	}
	read := func() configRow {
		t.Helper()
		var doc struct{ Result struct{ Devices []configRow } }
		if err := json.Unmarshal([]byte(statusOutput(t, scope, true)), &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.Result.Devices) != 1 {
			t.Fatal("missing status row")
		}
		row := doc.Result.Devices[0]
		if row.Runtime == nil || row.Runtime.Failure != runtime.Failure || !row.Runtime.LastAttempt.Equal(runtime.LastAttempt) || !row.RecordedAt.IsZero() {
			t.Fatal("runtime status changed")
		}
		return row
	}
	observe := func(mode cache.Mode, ttl time.Duration, fetch func(context.Context) (string, error)) (archive.Observation, error) {
		return a.Observe(ctx, d, d.Labels["view"], mode, ttl, fetch)
	}
	if _, err := observe(cache.ModeOffline, time.Hour, nil); !errors.Is(err, archive.ErrNotFound) || read().Refresh != nil {
		t.Fatal("offline miss recorded an attempt")
	}
	denied := failure.New(failure.CodeAuth, "private-marker")
	fail := func(context.Context) (string, error) { return "", denied }
	if _, err := observe(cache.ModeAuto, time.Hour, fail); !errors.Is(err, denied) || strings.Contains(err.Error(), "private-marker") {
		t.Fatal("failure classification or redaction")
	}
	// Read back through a separate archive handle.
	a, err = archive.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	first := read()
	if first.Configuration != nil || first.Refresh == nil || first.Refresh.LastAttempt.IsZero() || !first.Refresh.LastSuccess.IsZero() || first.Refresh.Failure != failure.CodeAuth {
		t.Fatal("failed first attempt has invented evidence")
	}
	receipt := first.Refresh.Receipt
	if receipt == nil || receipt.Source != cache.SourceUnavailable || receipt.Stored || len(receipt.Dimensions) != 1 || !receipt.Dimensions[0].ObservedAt.IsZero() {
		t.Fatal("first failure receipt")
	}
	off, err := observe(cache.ModeOffline, time.Hour, nil)
	if !errors.Is(err, archive.ErrNotFound) || off.Attempt == nil || !off.Attempt.LastAttempt.Equal(first.Refresh.LastAttempt) {
		t.Fatal("offline failure receipt")
	}
	if !strings.Contains(statusOutput(t, scope, false), string(failure.CodeAuth)) {
		t.Fatal("text status omitted configuration failure")
	}
	fetch := func(context.Context) (string, error) { return "private-marker configuration", nil }
	live, err := observe(cache.ModeLive, time.Hour, fetch)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := observe(cache.ModeAuto, time.Nanosecond, fail)
	if err != nil || !errors.Is(stale.RefreshError, denied) || !stale.Cached || stale.Text != live.Text || stale.RecordedAt != live.RecordedAt {
		t.Fatal("stale fallback lost successful observation")
	}
	row := read()
	if row.Configuration == nil || row.Configuration.Checked != live.RecordedAt || row.Refresh.LastSuccess != live.RecordedAt || row.Refresh.Receipt.Source != cache.SourceUnavailable || !row.Refresh.Receipt.Dimensions[0].ObservedAt.IsZero() || stale.Receipt.Source != cache.SourceFallback || stale.Receipt.Dimensions[0].ObservedAt != live.RecordedAt {
		t.Fatal("fallback receipt or observation time")
	}
	// Extending the TTL cannot turn a failed refresh into a cache hit.
	// Without a reader there is no new attempt to report.
	if got, err := observe(cache.ModeAuto, time.Hour, nil); err == nil || got.Text != "" || read().Refresh.LastAttempt != row.Refresh.LastAttempt {
		t.Fatal("automatic read concealed or replaced a failed attempt")
	}
	retried := false
	fallback, err := observe(cache.ModeAuto, time.Hour, func(ctx context.Context) (string, error) {
		retried = true
		return fail(ctx)
	})
	if err != nil || !retried || !errors.Is(fallback.RefreshError, denied) || !fallback.Cached || fallback.Receipt.Source != cache.SourceFallback || fallback.RecordedAt != live.RecordedAt || fallback.Text != live.Text {
		t.Fatal("failed retry must preserve the original observation as a fallback")
	}
	row = read()
	if row.Refresh.Failure != failure.CodeAuth || row.Refresh.LastAttempt != fallback.Attempt.LastAttempt || row.Refresh.LastSuccess != live.RecordedAt || row.Configuration.Checked != live.RecordedAt {
		t.Fatal("status lost the failed retry or advanced the observation time")
	}
	strict, err := observe(cache.ModeLive, time.Hour, fail)
	if !errors.Is(err, denied) || strict.Text != "" || strict.Attempt.Receipt.Source != cache.SourceUnavailable {
		t.Fatal("strict refresh used cached data")
	}
	off, err = observe(cache.ModeOffline, time.Hour, nil)
	if err != nil || off.Text != live.Text || off.RecordedAt != live.RecordedAt || off.Attempt.LastAttempt != strict.Attempt.LastAttempt {
		t.Fatal("offline read after strict failure")
	}
	recovered, err := observe(cache.ModeLive, time.Hour, fetch)
	if err != nil {
		t.Fatal(err)
	}
	row = read()
	if row.Refresh.Failed() || row.Refresh.Receipt.Source != cache.SourceCollected || row.Refresh.LastSuccess != recovered.RecordedAt || row.Configuration.Version.Seq != 1 || row.Configuration.Checked != recovered.RecordedAt {
		t.Fatal("unchanged recovery did not replace failure atomically")
	}
	fresh, err := observe(cache.ModeAuto, time.Hour, nil)
	if err != nil || !fresh.Cached || fresh.Receipt.Source != cache.SourceReused || fresh.RefreshError != nil || fresh.RecordedAt != recovered.RecordedAt || fresh.Attempt.LastAttempt != row.Refresh.LastAttempt || read().Refresh.LastAttempt != row.Refresh.LastAttempt {
		t.Fatal("fresh hit after recovery changed the successful attempt")
	}
}
