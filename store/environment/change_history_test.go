package environment_test

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"testing"

	"github.com/gatework/netops/v2/store/environment"
)

func TestChangeHistory(t *testing.T) {
	t.Parallel()
	ctx, root := t.Context(), t.TempDir()
	if _, err := environment.ChangeHistory(ctx, root, "lab", "baseline", "", 5); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing database: %v", err)
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatalf("read changed empty directory: %v", err)
	}
	for _, r := range []struct{ module, plan, attempt string }{{"baseline", "a", "r1"}, {"baseline", "b", "r2"}, {"other", "foreign", "r3"}} {
		if err := environment.IndexChange(ctx, root, "lab", r.module, r.plan, r.attempt, "registered"); err != nil {
			t.Fatal(err)
		}
	}
	one, err := environment.ChangeHistory(ctx, root, "lab", "baseline", "a", 2)
	if err != nil || len(one) != 1 || one[0].ID != "r1" || one[0].ObservedAt.IsZero() {
		t.Fatalf("plan: %+v %v", one, err)
	}
	rows, err := environment.ChangeHistory(ctx, root, "lab", "baseline", "", 1)
	if err != nil || len(rows) != 1 || rows[0].ID != "r2" {
		t.Fatalf("latest: %+v %v", rows, err)
	}
	if _, err := environment.ChangeHistory(environment.WithPrivateEnvironment(ctx, "other"), root, "lab", "baseline", "", 2); err == nil {
		t.Fatal("mismatched environment")
	}
	if _, err := environment.ChangeHistory(ctx, root, "lab", "baseline", "", 0); err == nil {
		t.Fatal("unbounded query")
	}
}

func TestVisitChangeHistory(t *testing.T) {
	t.Parallel()
	ctx, root := t.Context(), t.TempDir()
	var ids []string
	add := func(e environment.ChangeEntry) error {
		ids = append(ids, e.PlanID+"/"+e.ID)
		return nil
	}
	if err := environment.VisitChangeHistory(ctx, root, "lab", "baseline", "", add); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatal("created missing history")
	}
	for _, row := range []struct{ module, plan, attempt string }{
		{"baseline", "b", "r3"}, {"baseline", "a", "r2"}, {"other", "foreign", "r4"},
		{"baseline", "a", "r1"}, {"baseline", "a", "r2"},
	} {
		if err := environment.IndexChange(ctx, root, "lab", row.module, row.plan, row.attempt, "registered"); err != nil {
			t.Fatal(err)
		}
	}
	if err := environment.VisitChangeHistory(ctx, root, "lab", "baseline", "", add); err != nil || !slices.Equal(ids, []string{"a/r1", "a/r2", "b/r3"}) {
		t.Fatalf("all plans: %v %v", ids, err)
	}
	ids = nil
	if err := environment.VisitChangeHistory(ctx, root, "lab", "baseline", "b", add); err != nil || !slices.Equal(ids, []string{"b/r3"}) {
		t.Fatalf("one plan: %v %v", ids, err)
	}
	stop := errors.New("stop")
	if err := environment.VisitChangeHistory(ctx, root, "lab", "baseline", "", func(environment.ChangeEntry) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if err := environment.VisitChangeHistory(environment.WithPrivateEnvironment(ctx, "other"), root, "lab", "baseline", "", add); err == nil {
		t.Fatal("mismatched environment")
	}
}
