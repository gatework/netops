package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/capture"
)

func stageCapture(n int, value string) capture.Capture {
	c := capture.Capture{Host: netip.MustParseAddr("192.0.2.42")}
	for i := range n {
		c.Outputs = append(c.Outputs, capture.Output{Command: fmt.Sprintf("show %d", i), Raw: value, RecordedAt: time.Unix(100, 0)})
	}
	return c
}

func TestFreshStageCancellationAndCollisions(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"hardlink", "symlink", "cancel", "invalid-output"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			root := t.TempDir()
			old := stageCapture(1, "original")
			dir := filepath.Join(root, old.Host.String())
			if err := WriteDir(ctx, dir, old); err != nil {
				t.Fatal(err)
			}
			updated := stageCapture(17, "new")
			parent, cancel := context.WithCancel(ctx)
			defer cancel()
			err := writeGeneration(parent, dir, func(staging string) error {
				if info, err := os.Stat(staging); err != nil || info.Mode().Perm()&0077 != 0 {
					t.Fatalf("staging permissions: %v %v", info, err)
				}
				// Even a partial directory with a complete file pair is not a
				// visible device. A simulated collision must not alter a live link.
				base := outputName(1, old.Outputs[0].Command) + ".json"
				src, dst := filepath.Join(dir, base), filepath.Join(staging, base)
				switch fault {
				case "hardlink":
					if err := os.Link(src, dst); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					if err := os.Symlink(src, dst); err != nil {
						t.Fatal(err)
					}
				case "invalid-output":
					updated.Outputs[12].Command = ""
				}
				if err := writeFreshOutputs(parent, staging, updated, exportScope{}); err != nil {
					return err
				}
				if fault != "cancel" {
					t.Fatal("unexpected staging success")
				}
				files, err := os.ReadDir(staging)
				if err != nil || len(files) != 2*len(updated.Outputs) {
					t.Fatalf("incomplete private generation: %d %v", len(files), err)
				}
				for _, entry := range files {
					info, err := entry.Info()
					if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
						t.Fatal(entry, err)
					}
				}
				assertOldGeneration(parent, t, root, dir)
				cancel()
				return nil
			})
			if err == nil || fault == "cancel" && !errors.Is(err, context.Canceled) || (fault == "symlink" || fault == "hardlink") && !errors.Is(err, fs.ErrExist) {
				t.Fatalf("fault %s: %v", fault, err)
			}
			assertOldGeneration(ctx, t, root, dir)
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 {
				t.Fatalf("aborted stage not reclaimed: %v %v", entries, err)
			}
		})
	}
}

func assertOldGeneration(ctx context.Context, t *testing.T, root, dir string) {
	t.Helper()
	paths, err := List(root)
	if err != nil || len(paths) != 1 || paths[0] != dir {
		t.Fatalf("temporary directory became visible: %v %v", paths, err)
	}
	c, err := ReadDir(ctx, dir)
	if err != nil || len(c.Outputs) != 1 || c.Outputs[0].Raw != "original" {
		t.Fatalf("live generation damaged: %v %v", c, err)
	}
}

func TestFreshStageOrderingAndRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	c := stageCapture(32, "new")
	dir := filepath.Join(root, c.Host.String())
	for i := range c.Outputs {
		c.Outputs[i].Raw = fmt.Sprintf("output #%d", i)
	}
	// A crashed writer may leave a hidden staging directory with a single
	// orphaned file. Discovery and subsequent publication must ignore it.
	stage := filepath.Join(root, "."+c.Host.String()+".interrupted")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeFreshFile(ctx, filepath.Join(stage, "01-orphan.txt"), "unpaired"); err != nil {
		t.Fatal(err)
	}
	if entries, err := List(root); err != nil || len(entries) != 0 {
		t.Fatal("unfinished generation surfaced", entries, err)
	}
	if err := WriteDir(ctx, dir, c); err != nil {
		t.Fatal(err)
	}
	got, err := ReadDir(ctx, dir)
	if err != nil || len(got.Outputs) != len(c.Outputs) {
		t.Fatalf("recovered generation: %d %v", len(got.Outputs), err)
	}
	for i, o := range got.Outputs {
		if o.Command != c.Outputs[i].Command || o.Raw != c.Outputs[i].Raw {
			t.Fatalf("output %d lost order", i)
		}
	}
}
