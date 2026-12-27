package disk_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/store/disk"
)

func TestWriteFilePrivateReplacement(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "index.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if r, err := disk.WriteFile(ctx, path, []byte("canceled")); !errors.Is(err, context.Canceled) || r.Committed || r.Durable {
		t.Fatalf("canceled replacement: %+v, %v", r, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
		t.Fatalf("canceled write changed destination: %v", err)
	}

	r, err := disk.WriteFile(t.Context(), path, []byte("new"))
	if err != nil || !r.Committed || !r.Durable || r.Path != path {
		t.Fatalf("replacement: %+v, %v", r, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(old, info) || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected a private new file, got %v", info.Mode())
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
		t.Fatalf("read replacement: %v", err)
	}
}

func TestWriteFileFailedReplaceCleansUp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dest := filepath.Join(dir, "busy")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	if r, err := disk.WriteFile(t.Context(), dest, []byte("new")); err == nil || r.Committed || r.Durable {
		t.Fatalf("failed replacement: %+v, %v", r, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "busy" || !entries[0].IsDir() {
		t.Fatalf("unexpected entries after failed replacement: %v, %v", entries, err)
	}
}
