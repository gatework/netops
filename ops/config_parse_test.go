package ops_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/baseline"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/parse"
	"github.com/gatework/netops/v2/store/archive"
)

func TestConfigCancellationClassification(t *testing.T) {
	t.Parallel()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer stop()
	for _, ctx := range []context.Context{cancelled, expired} {
		_, compareErr := ops.Compare(ctx, "", "", "private-label", "two", config.Dialect{})
		_, complianceErr := ops.Compliance(ctx, device.Device{}, "", config.Dialect{}, baseline.Profile{})
		for _, err := range []error{compareErr, complianceErr} {
			if !errors.Is(err, ctx.Err()) || failure.Primary(err) != failure.Primary(ctx.Err()) || strings.Contains(err.Error(), "private-label") {
				t.Fatalf("parse cancellation misclassified or exposed labels: %v", err)
			}
		}
	}
}

func TestConfigDepthFailureStopsOperations(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for i := range parse.MaxDepth + 1 {
		b.WriteString(strings.Repeat(" ", i) + "private-command\n")
	}
	text := b.String()
	a, err := archive.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	targets := devices(1)
	d := &configDialer{text: text}
	dialect := func(device.Device) config.Dialect { return config.Dialect{} }
	backup, err := ops.Backup(t.Context(), ops.BackupRequest{Devices: targets, Dialer: d, Archive: a, Dialect: dialect})
	if err != nil || len(backup.Results) != 1 {
		t.Fatalf("backup: %v", err)
	}
	syncResult, err := ops.CheckSync(t.Context(), ops.CheckSyncRequest{Devices: targets, Dialer: d, Versions: a, Dialect: dialect})
	if err != nil || len(syncResult.Results) != 1 {
		t.Fatalf("sync: %v", err)
	}
	_, compareErr := ops.Compare(t.Context(), "", text, "one", "two", config.Dialect{})
	for _, err := range []error{backup.Results[0].Err, syncResult.Results[0].Err, compareErr} {
		if !errors.Is(err, parse.ErrLimit) || failure.Primary(err) != failure.CodeLimit || strings.Contains(err.Error(), "private-command") {
			t.Fatalf("misclassified tree overflow: %v", err)
		}
	}
}
