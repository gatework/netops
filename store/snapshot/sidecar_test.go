package snapshot_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/disk"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestReadSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "01-clock.json")
	for _, tc := range []struct {
		name, body string
		success    bool
		wantErr    error
	}{
		{"current metadata without body", `{"schema":1,"command":"clock","success":true,"bytes":7}`, true, nil},
		{"legacy explicit failure", `{"command":"clock","success":false,"bytes":7}`, false, nil},
		{"legacy conflicting result", `{"command":"clock","success":true,"error":"command_failed","bytes":7}`, false, nil},
		{"legacy omitted success", `{"command":"clock","bytes":7}`, false, nil},
		{"invalid JSON", "{", false, snapshot.ErrCorrupt},
		{"no command", `{"schema":1}`, false, snapshot.ErrCorrupt},
		{"unknown schema", `{"command":"clock","schema":3}`, false, snapshot.ErrCorrupt},
		{"oversize", strings.Repeat(" ", 1<<20+1), false, disk.ErrUnsafe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			meta, err := snapshot.ReadSidecar(t.Context(), path)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if err == nil && (meta.Command != "clock" || meta.Success != tc.success || meta.Bytes != 7) {
				t.Fatalf("metadata = %+v", meta)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := snapshot.ReadSidecar(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}
}

func TestLegacyFailureWithoutBodyPreservesOtherAnswers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("good.json", `{"command":"good","success":true,"bytes":2}`)
	write("good.output", "ok")
	write("bad.json", `{"command":"bad","success":false,"error":"deadline_exceeded"}`)
	read := func(want failure.Code) {
		t.Helper()
		c, err := snapshot.ReadLegacyDir(t.Context(), dir, nil)
		good, ok := c.Answer("good")
		bad, seen := c.Output("bad")
		if err != nil || !ok || good.Raw != "ok" || !seen || bad.Failure != want {
			t.Fatalf("good %v, failed command %v, err %v", ok, bad.Failure, err)
		}
	}
	read(failure.CodeTimeout)
	write("bad.json", `{"command":"bad","success":true,"error":"command_failed"}`)
	write("bad.output", "partial")
	read(failure.CodeRejected)
	write("bad.json", `{"command":"bad","success":false,"error":"deadline_exceeded","bytes":8}`)
	if _, err := snapshot.ReadLegacyDir(t.Context(), dir, nil); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("declared size mismatch: %v", err)
	}
}

func TestFixedExportInferenceIsScoped(t *testing.T) {
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(st.Root(), host.String())
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("01-old.json", `{"command":"old"}`)
	write("01-old.output", "answer")
	write("02-missing.json", `{"command":"missing"}`)
	keep := func(cmd string) bool { return cmd == "old" }
	meta, err := snapshot.ReadSidecar(t.Context(), filepath.Join(dir, "01-old.json"))
	if err != nil || meta.Success {
		t.Fatal("metadata alone cannot infer success", err)
	}
	got, err := snapshot.ReadLegacyDir(t.Context(), dir, keep)
	if err != nil || len(got.Outputs) != 1 || !got.Outputs[0].OK() {
		t.Fatal("fixed export selection", err)
	}
	if _, err := snapshot.ReadLegacyDir(t.Context(), dir, func(cmd string) bool { return cmd == "missing" }); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing body: %v", err)
	}
	if _, err := snapshot.ReadDir(t.Context(), dir); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("strict full read: %v", err)
	}
	if _, err := snapshot.ReadDirSome(t.Context(), dir, keep); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("strict selected read: %v", err)
	}
	if _, _, err := st.LoadCommands(t.Context(), host, []string{"old"}); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("strict stored read: %v", err)
	}
	write("01-old.json", `{"command":"old","bytes":6,"success":true}`)
	if _, err := snapshot.ReadDirSome(t.Context(), dir, keep); err != nil {
		t.Fatalf("export selection opened unselected output: %v", err)
	}
	if _, _, err := st.LoadCommands(t.Context(), host, []string{"old"}); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("unversioned export accepted as private runtime state: %v", err)
	}
	write("01-old.json", `{"command":"old","sha256":"wrong"}`)
	if _, err := snapshot.ReadLegacyDir(t.Context(), dir, keep); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("legacy digest mismatch: %v", err)
	}
}
