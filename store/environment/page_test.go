package environment

import (
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func pageRoot(tb testing.TB, data []byte) fs.FS {
	tb.Helper()
	dir := tb.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pages"), data, 0o600); err != nil {
		tb.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := root.Close(); err != nil {
			tb.Error(err)
		}
	})
	return root.FS()
}

func pageReader(tb testing.TB, src fs.FS) io.ReadSeeker {
	tb.Helper()
	f, err := src.Open("pages")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := f.Close(); err != nil {
			tb.Error(err)
		}
	})
	r, ok := f.(io.ReadSeeker)
	if !ok {
		tb.Fatal("VFS requires a seekable file")
	}
	return r
}

func TestPageFS(t *testing.T) {
	t.Parallel()
	src := pageFS{pageRoot(t, []byte("01234567"))}
	for _, invalid := range []string{".", "../pages", "/pages"} {
		if f, err := src.Open(invalid); err == nil {
			_ = f.Close()
			t.Fatalf("opened %q", invalid)
		}
	}
	a, b := pageReader(t, src), pageReader(t, src)
	if _, err := a.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("negative offset accepted")
	}
	if _, err := a.Seek(6, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if n, err := io.ReadFull(b, buf); err != nil || n != 4 || string(buf) != "0123" {
		t.Fatalf("independent cursor: %q, %v", buf, err)
	}
	if n, err := io.ReadFull(a, buf); !errors.Is(err, io.ErrUnexpectedEOF) || n != 2 || string(buf[:n]) != "67" {
		t.Fatalf("short page: %d, %v", n, err)
	}
	if _, err := a.Seek(1, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(a, buf); err != nil || string(buf) != "1234" {
		t.Fatalf("reseek: %q, %v", buf, err)
	}
}

func TestPageFSReadWAL(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	ctx := t.Context()
	w, err := OpenDomainWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.SetMaxOpenConns(1)
	if _, err = w.ExecContext(ctx, `PRAGMA wal_autocheckpoint=0;
        CREATE TABLE sample(value INTEGER);
        PRAGMA wal_checkpoint(TRUNCATE);
        INSERT INTO sample VALUES(1)`); err != nil {
		t.Fatal(err)
	}

	readValue := func() (int, error) {
		var got int
		err := Read(ctx, path, func(db *sql.DB) error {
			return db.QueryRowContext(ctx, "SELECT value FROM sample").Scan(&got)
		})
		return got, err
	}
	// The first row exists only in the active WAL. Each connection has its
	// own cursors and must see the same committed value.
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			if got, err := readValue(); err != nil || got != 1 {
				t.Errorf("concurrent WAL read %d, %v", got, err)
			}
		})
	}
	readers.Wait()

	err = Read(ctx, path, func(*sql.DB) error {
		if _, writeErr := w.ExecContext(ctx, "UPDATE sample SET value=2"); writeErr != nil {
			t.Fatal(writeErr)
		}
		return nil
	})
	if !errors.Is(err, ErrGenerationChanged) {
		t.Fatalf("accepted crossing a WAL commit: %v", err)
	}
	if got, err := readValue(); err != nil || got != 2 {
		t.Fatalf("after commit: %d, %v", got, err)
	}
}

// BenchmarkPageSeekRead reproduces the SQLite VFS seek/read pair on a warm
// file, excluding SQL and connection setup.
func BenchmarkPageSeekRead(b *testing.B) {
	const size, pages = 4096, 512
	src := pageRoot(b, make([]byte, size*pages))
	for _, tc := range []struct {
		name string
		src  fs.FS
	}{{"file", src}, {"positioned", pageFS{src}}} {
		b.Run(tc.name, func(b *testing.B) {
			r := pageReader(b, tc.src)
			buf := make([]byte, size)
			b.SetBytes(size)
			b.ReportAllocs()
			page := 0
			for b.Loop() {
				page = (page + 97) % pages
				if _, err := r.Seek(int64(page*size), io.SeekStart); err != nil {
					b.Fatal(err)
				}
				if _, err := io.ReadFull(r, buf); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
