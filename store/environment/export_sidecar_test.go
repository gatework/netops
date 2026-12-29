package environment_test

import (
	"os"
	"path/filepath"
	"testing"

	env "github.com/gatework/netops/v2/store/environment"
)

func TestHistoryBackupSidecar(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "db.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		out := path + suffix
		if _, err := env.WriteExport(ctx, path, out, "", true); err == nil {
			t.Fatalf("backup published at reserved SQLite path %s", suffix)
		}
		if _, err := os.Lstat(out); !os.IsNotExist(err) {
			t.Fatalf("sidecar %s exists: %v", suffix, err)
		}
	}
}
