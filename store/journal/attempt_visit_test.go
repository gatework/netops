package journal_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/gatework/netops/v2/store/journal"
)

func TestVisitAttempts(t *testing.T) {
	t.Parallel()
	ctx, root := t.Context(), t.TempDir()
	var all []string
	for _, plan := range []string{"b", "a", "a"} {
		a, err := journal.StartAttempt(ctx, root, plan)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, plan+"/"+a.ID)
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(all)
	j, err := journal.OpenExisting(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for plan, want := range map[string][]string{"": all, "a": all[:2], "missing": nil} {
		var got []string
		err := j.VisitAttempts(ctx, plan, func(p, id string) error {
			got = append(got, p+"/"+id)
			return nil
		})
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("plan %q: %v, %v", plan, got, err)
		}
	}
	stop := errors.New("stop")
	if err := j.VisitAttempts(ctx, "", func(string, string) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
}
