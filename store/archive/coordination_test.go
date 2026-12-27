package archive_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"
)

func TestCrossProcessPublicationLock(t *testing.T) {
	t.Parallel()
	if root := os.Getenv("NETOPS_TEST_PUBLICATION_DIR"); root != "" {
		checkPublicationLock(t, root, os.Getenv("NETOPS_TEST_PUBLICATION_MODE"))
		return
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"shared", "exclusive"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			lock := st.LockShared
			if mode == "exclusive" {
				lock = st.Lock
			}
			held, err := lock(t.Context(), "archive-publication", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "-test.run=^TestCrossProcessPublicationLock$")
			cmd.Env = append(os.Environ(), "NETOPS_TEST_PUBLICATION_DIR="+st.Root(), "NETOPS_TEST_PUBLICATION_MODE="+mode)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("lock helper: %v, %s", err, out)
			}
		})
	}
}

func checkPublicationLock(t *testing.T, root, mode string) {
	t.Helper()
	a, err := archive.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	if mode == "shared" {
		if _, err := a.Put(t.Context(), backup("one", day)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	switch mode {
	case "shared":
		_, err = a.Prune(ctx, archive.Retention{}, day)
	case "exclusive":
		_, err = a.Put(ctx, backup("two", day))
	default:
		t.Fatal("invalid mode")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("conflicting operation passed %s lock: %v", mode, err)
	}
}
