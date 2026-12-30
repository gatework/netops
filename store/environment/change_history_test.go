package environment_test

import (
	"errors"
	"io/fs"
	"os"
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
