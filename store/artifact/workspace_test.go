package artifact_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/store/artifact"
)

func TestInputShapeBudgetAndPublication(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(relative string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, relative), []byte("recorded"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "set"), 0700); err != nil {
		t.Fatal(err)
	}
	write("set/a.txt")
	write("extra.txt")
	at := time.Unix(1772784000, 0)
	if err := os.Chtimes(filepath.Join(root, "set", "a.txt"), at, at); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind      artifact.InputKind
		file, dir bool
	}{
		{artifact.FileOnly, true, false}, {artifact.DirectoryOnly, false, true}, {artifact.FileOrDirectory, true, true},
	} {
		w := artifact.New(root, "fixture", artifact.Options{PreserveTimes: true, MaxFiles: 1})
		t.Cleanup(w.Close)
		for _, example := range []struct {
			ref      string
			accepted bool
		}{{"set/a.txt", tc.file}, {"set", tc.dir}} {
			if _, err := w.Stage(t.Context(), example.ref, tc.kind); (err == nil) != example.accepted {
				t.Fatalf("kind=%v ref=%s: %v", tc.kind, example.ref, err)
			}
		}
		if _, err := w.Stage(t.Context(), "extra.txt", artifact.FileOnly); err == nil {
			t.Fatal("distinct file escaped shared input limit")
		}
		stagedDir, err := w.StageIsolated(t.Context(), "set", artifact.DirectoryOnly)
		if err != nil {
			t.Fatal(err)
		}
		if stat, err := os.Stat(filepath.Join(stagedDir, "a.txt")); err != nil || !stat.ModTime().Equal(at) {
			t.Fatal(stat, err)
		}
	}
	w := artifact.New(root, "fixture", artifact.Options{PreserveTimes: true})
	defer w.Close()
	out, err := w.CreateOutputDir()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(out, "result.txt"), []byte("result"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(root, "extra.txt"), filepath.Join(out, "unsafe")); err != nil {
		t.Fatal(err)
	}
	if _, _, err = w.PublishDirectory(t.Context()); err == nil {
		t.Fatal("published a symlink")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 2 {
		t.Fatalf("failed publish left files: %v %v", entries, err)
	}
	if err = os.Remove(filepath.Join(out, "unsafe")); err != nil {
		t.Fatal(err)
	}
	name, files, err := w.PublishDirectory(t.Context())
	if err != nil || len(files) != 1 || files[0] != name+"/result.txt" {
		t.Fatal(name, files, err)
	}
	if _, err = os.Stat(filepath.Join(root, files[0])); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(root, "set"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Stage(t.Context(), "alias/a.txt", artifact.FileOnly); err == nil {
		t.Fatal("accepted a linked parent")
	}
	if _, err = w.Stage(t.Context(), "missing", artifact.FileOnly); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestManagedStaging(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{true, false} {
		env := filepath.Join(t.TempDir(), "environments", "lab")
		if err := os.MkdirAll(env, 0700); err != nil {
			t.Fatal(err)
		}
		files := artifact.New(filepath.Join(env, "artifacts"), "fabric", artifact.Options{})
		t.Cleanup(files.Close)
		if linked {
			out := t.TempDir()
			if err := os.Symlink(out, filepath.Join(env, "run")); err != nil {
				t.Fatal(err)
			}
			if err := files.EnsureWork(); err == nil {
				t.Fatal("accepted linked run directory")
			}
			if children, err := os.ReadDir(out); err != nil || len(children) != 0 {
				t.Fatal(children, err)
			}
			continue
		}
		if err := files.EnsureWork(); err != nil {
			t.Fatal(err)
		}
		if filepath.Dir(files.WorkDir()) != filepath.Join(env, "run", "fabric", "tmp") {
			t.Fatal(files.WorkDir())
		}
	}
}
