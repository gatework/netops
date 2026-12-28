package environment_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/store/environment"
)

func TestOutcomeScopeAndAtomicity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	m := handoffMember(t)
	c := environment.NewCollection("wireless", time.Now().UTC())
	c.Devices = []environment.Member{m}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	ref := environment.CollectionRef{Environment: "lab", Module: c.Module, ID: c.ID}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	o := assess.Observation{DeviceKey: m.Receipt.DeviceKey(), Subject: "station", Rule: "auth", Status: "fail", ObservedAt: c.Started, Policy: "p", Severity: "high"}
	save := func(rows ...assess.Observation) error {
		return environment.PublishOutcomes(ctx, root, "lab", c.ID, rows)
	}
	for range 2 {
		if err := save(o); err != nil {
			t.Fatal(err)
		}
	}
	other := o
	other.Subject = "other"
	altered := o
	altered.Status = "pass"
	if err := save(other, altered); err == nil {
		t.Fatal("changed assessment")
	}
	if err := save(other); err == nil {
		t.Fatal("replaced evaluation object")
	}
	if _, err := environment.OutcomesFor(ctx, path, ref, []string{}); !errors.Is(err, environment.ErrReplayUnavailable) {
		t.Fatal(err)
	}
	row := environment.Finding{DeviceKey: o.DeviceKey, Rule: o.Rule, Status: altered.Status}
	if err := environment.PublishEvaluation(ctx, root, "lab", c.ID, []environment.Finding{row}, []assess.Observation{altered}); err == nil {
		t.Fatal("conflict accepted")
	}
	var n int
	if err := environment.Read(ctx, path, func(db *sql.DB) error { return db.QueryRowContext(ctx, "SELECT count(*) FROM findings").Scan(&n) }); err != nil || n != 0 {
		t.Fatalf("partial evaluation: %d %v", n, err)
	}
	got, err := environment.Outcomes(ctx, path, ref)
	if err != nil || len(got) != 1 || !cmp.Equal(got[0], o) {
		t.Fatal(got, err)
	}
	dst := filepath.Join(root, "public.sqlite")
	if err := environment.Export(ctx, path, dst, false); err != nil {
		t.Fatal(err)
	}
	if _, err := environment.Outcomes(ctx, dst, ref); !errors.Is(err, environment.ErrReplayUnavailable) {
		t.Fatal(err)
	}
	ref.Module = "fabric"
	if _, err := environment.Outcomes(ctx, path, ref); !errors.Is(err, environment.ErrReplayUnavailable) {
		t.Fatal(err)
	}
}
