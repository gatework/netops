package snapshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/disk"
)

func TestReadSizedBodyEnforcesOpenSize(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "output.txt")
	raw := bytes.Repeat([]byte{0, '\r', '\n', 0xff}, 1<<15+3)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	want := string(evidence.DigestOf(raw))
	for _, tc := range []struct {
		name   string
		size   int
		retain bool
		err    error
	}{
		{"exact", len(raw), true, nil},
		{"digest only", len(raw), false, nil},
		{"grew", len(raw) - 1, true, ErrCorrupt},
		{"grew from empty", 0, false, ErrCorrupt},
		{"truncated", len(raw) + 1, true, ErrCorrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			body, sha, err := readSizedBody(t.Context(), f, tc.size, tc.retain)
			if !errors.Is(err, tc.err) {
				t.Fatalf("read error: %v", err)
			}
			if err != nil {
				if body != "" || sha != "" {
					t.Fatal("returned partial body or digest")
				}
				return
			}
			if sha != want || tc.retain && body != string(raw) || !tc.retain && body != "" {
				t.Fatal("changed raw bytes or digest")
			}
		})
	}
}

func TestBodyFileLimitsAndCancellation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "body.txt")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, MaxOutput+1); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{dir, path} {
		if _, _, err := readBodyFile(t.Context(), name, nil, true); !errors.Is(err, disk.ErrUnsafe) {
			t.Fatalf("unsafe file: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := readBodyFile(ctx, path, nil, false); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDuplicateSnapshotBodiesRequireSameDigest(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "192.0.2.1")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "01-clock")
	raw := strings.Repeat("a", 65537)
	meta := fmt.Sprintf(`{"command":"clock","success":true,"bytes":%d,"sha256":%q}`, len(raw), evidence.DigestString(raw))
	for ext, data := range map[string]string{".json": meta, ".txt": raw, ".output": raw} {
		if err := os.WriteFile(base+ext, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ReadDir(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".output", []byte(raw[:len(raw)-1]+"b"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDir(t.Context(), dir); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("same-length conflict: %v", err)
	}
}
