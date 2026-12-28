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

// Rehearse the whole private backup and rotation, including the intersection
// of identity rejection with the last useful reading and the daily sample.
func TestRotationProtectsTrustedObservations(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		age      int
		addFresh bool
	}{
		{"sole-current", 55, false},
		{"daily", 10, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, dir := t.Context(), t.TempDir()
			path, backup := filepath.Join(dir, "lab.sqlite"), filepath.Join(dir, "copy.sqlite")
			now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			d := device.Device{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}
			db, err := env.OpenWriter(ctx, path, "lab")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			save := func(id string, at time.Time, conflict bool) {
				t.Helper()
				c := historyFixture(d, at, id, id, "cpu")
				if conflict {
					c.Devices[0].Receipt.Dimensions[0].Commands[0].Identity = cache.IdentityMismatch
					c.Devices[0].Capture.Outputs[0].Identity = cache.IdentityMismatch
				}
				if err := db.Save(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			at := now.AddDate(0, 0, -test.age)
			save("expired", at.Add(-time.Hour), false)
			save("valid", at, false)
			if test.addFresh {
				save("conflict", at.Add(time.Hour), true)
				save("fresh", now, false)
			} else {
				save("conflict", now, true)
			}
			current := func() env.DimensionState {
				t.Helper()
				got, err := env.CurrentDimensions(ctx, path, "lab", "unit", nil, nil)
				if err != nil || len(got) != 1 {
					t.Fatal(got, err)
				}
				return got[0]
			}
			before := current()
			policy := env.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30}
			pre, err := env.PreviewHistory(ctx, path, "lab", policy, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := env.Export(ctx, path, backup, true); err != nil {
				t.Fatal(err)
			}
			post, err := env.PruneHistory(ctx, path, "lab", backup, policy, now, pre.Digest)
			if err != nil {
				t.Fatal(err)
			}
			if after := current(); after != before {
				t.Errorf("rotation changed current: before=%+v after=%+v", before, after)
			}
			if _, err := env.LoadMember(ctx, path, "valid", cache.DeviceKey(d, "")); err != nil {
				t.Errorf("trusted sample retired: %v", err)
			}
			if post.Removed != 1 || pre.Candidates != 1 {
				t.Errorf("only expired should be retired: %v", post)
			}
		})
	}
}

func TestConfigurationRejectsConflictingReceipt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path, err := env.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.14")}
	c := historyFixture(d, time.Now().UTC(), "drift", "sensitive", "configuration")
	c.Devices[0].Capture.Outputs[0].Command = "running-config"
	c.Devices[0].Receipt.Dimensions[0].Commands[0].Command = "running-config"
	c.Devices[0].Receipt.Failure = failure.CodeDrifted
	if err := env.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	got, err := env.Configuration(ctx, path, d)
	if failure.Primary(err) != failure.CodeDrifted || got.Text != "" {
		t.Fatalf("conflicting receipt selected for reuse, err=%v", err)
	}
	pinned, err := env.LoadMember(ctx, path, c.ID, c.Devices[0].Receipt.DeviceKey())
	if err != nil || !pinned.Receipt.IdentityConflict() {
		t.Fatalf("pinned evidence lost: %v", err)
	}
}
