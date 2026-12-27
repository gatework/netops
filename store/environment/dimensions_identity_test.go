package environment_test

import (
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	env "github.com/gatework/netops/v2/store/environment"
)

func TestCurrentRejectsConflictingObservations(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for i, tc := range []struct {
		name   string
		reject func(*cache.Receipt)
		want   string
	}{
		{"first", func(r *cache.Receipt) {
			r.Identity = cache.IdentityMismatch
			r.Dimensions[0].Identity = cache.IdentityMismatch
			r.Dimensions[0].Commands[0].Identity = cache.IdentityMismatch
		}, ""},
		{"valid", nil, "valid"},
		{"member", func(r *cache.Receipt) { r.Failure = failure.CodeDrifted }, "valid"},
		{"dimension", func(r *cache.Receipt) {
			r.Dimensions[0].Identity = cache.IdentityMismatch
			r.Dimensions[0].Commands[0].Identity = cache.IdentityMismatch
		}, "valid"},
		{"command", func(r *cache.Receipt) { r.Dimensions[0].Commands[0].Identity = cache.IdentityMismatch }, "valid"},
		{"late", nil, "late"},
	} {
		at := now.Add(time.Duration(i) * time.Minute)
		c := historyFixture(d, at, tc.name, "ok", "cpu")
		if tc.name == "late" {
			c = historyFixture(d, now.Add(90*time.Second), tc.name, "ok", "cpu")
			c.Finished = at
		}
		if tc.reject != nil {
			tc.reject(&c.Devices[0].Receipt)
			c.Devices[0].Capture.Outputs[0].Identity = c.Devices[0].Receipt.Dimensions[0].Commands[0].Identity
		}
		if err := db.Save(ctx, c); err != nil {
			t.Fatal(tc.name, err)
		}
		rows, err := env.CurrentDimensions(ctx, path, "lab", "unit", nil, nil)
		if err != nil || len(rows) != 1 {
			t.Fatal(tc.name, err, rows)
		}
		got := rows[0]
		if got.AttemptID != tc.name || !got.AttemptAt.Equal(at) || got.CollectionID != tc.want ||
			got.Fallback != (tc.reject != nil && tc.want != "") || got.ObservedAt.IsZero() != (tc.want == "") {
			t.Errorf("%s: %+v", tc.name, got)
		}
		if tc.reject != nil {
			if got.Status != evidence.StatusFailed || got.MemberFailure != failure.CodeDrifted {
				t.Errorf("%s treated as current: %+v", tc.name, got)
			}
		} else if !got.Status.Complete() || got.MemberFailure != "" {
			t.Errorf("%s lost healthy sample: %+v", tc.name, got)
		}
	}
}
