package recording_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/store/environment"
	"github.com/gatework/netops/v2/store/recording"
)

func TestRequiresExplicitOptIn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := recording.Target{Root: root}
	for _, setting := range []string{"", "off", "false", "0"} {
		if open, err := target.Recorder(map[string]string{"EXPECT_RECORD": setting}); err != nil || open != nil {
			t.Fatalf("enabled for %q: %v", setting, err)
		}
	}
	if _, err := target.Recorder(map[string]string{"EXPECT_RECORD_REQUIRED": "yes"}); !errors.Is(err, recording.ErrConfig) {
		t.Fatalf("required recording silently disabled: %v", err)
	}
	for key, value := range map[string]string{"EXPECT_RECORD": "secret", "EXPECT_RECORD_FORMATS": "cast,secret", "EXPECT_RECORD_MAX_AGE": "-1h", "EXPECT_RECORD_MAX_SIZE": "9223372036854775807", "EXPECT_RECORD_REQUIRED": "secret"} {
		env := map[string]string{"EXPECT_RECORD": "on"}
		env[key] = value
		if _, err := target.Recorder(env); !errors.Is(err, recording.ErrConfig) || strings.Contains(err.Error(), value) {
			t.Errorf("%s: %v", key, err)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) > 0 {
		t.Fatalf("created files during validation: %v", err)
	}
}

func write(t *testing.T, open func(string) (*recording.Session, error)) {
	t.Helper()
	if open == nil {
		t.Fatal("missing recorder")
	}
	s, err := open("../a/peer")
	if err != nil {
		t.Fatal(err)
	}
	text := []byte("端口\r\n")
	if err := errors.Join(s.Sent([]byte("query\n")), s.Received(text[:1]), s.Received(text[1:]), s.Close(), s.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateFilesAndEncoding(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	target := recording.Target{Root: filepath.Join(home, "v2"), Home: home, Module: "demo", Environment: "lab"}
	open, err := target.Recorder(map[string]string{"EXPECT_RECORD": "on", "EXPECT_RECORD_DIR": "~/custom", "EXPECT_RECORD_FORMATS": "log,cast,JSONL,log", "EXPECT_RECORD_REQUIRED": "on"})
	if err != nil {
		t.Fatal(err)
	}
	write(t, open)
	if _, err := os.Stat(target.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory override also wrote database: %v", err)
	}
	paths, err := filepath.Glob(filepath.Join(home, "custom", "v2", "*", "*"))
	if err != nil || len(paths) != 3 {
		t.Fatalf("files = %v, err = %v", paths, err)
	}
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("private file: %v %v", info, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(path, ".log") {
			if !bytes.Contains(data, []byte(" >> query\n")) || !bytes.Contains(data, []byte(" << 端口\n")) {
				t.Fatalf("bad text: %q", data)
			}
			continue
		}
		for line := range bytes.Lines(data) {
			if !json.Valid(line) {
				t.Fatalf("invalid json: %s", line)
			}
		}
		if strings.HasSuffix(path, ".cast") {
			if !bytes.Contains(data, []byte(`"version":2`)) || !bytes.Contains(data, []byte(`"i","query`)) || !bytes.Contains(data, []byte(`"o","端口`)) {
				t.Fatalf("bad cast: %s", data)
			}
		} else if bytes.Contains(data, []byte("query")) || !bytes.Contains(data, []byte(`"msg":"close"`)) {
			t.Fatalf("JSONL must contain metadata only: %s", data)
		}
	}
}

func TestScopedDatabase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := recording.Target{Root: root, Module: "demo", Environment: "lab"}
	open, err := target.Recorder(map[string]string{"EXPECT_RECORD": "1", "EXPECT_RECORD_REQUIRED": "yes"})
	if err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("eager initialization")
	}
	write(t, open)
	ctx := t.Context()
	var formats, sessions int
	err = environment.Read(ctx, path, func(db *sql.DB) error {
		return db.QueryRowContext(ctx, "SELECT count(DISTINCT format), count(DISTINCT session_id) FROM private_transcripts WHERE module='demo' AND sha256 IS NOT NULL").Scan(&formats, &sessions)
	})
	if err != nil || formats != 2 || sessions != 1 {
		t.Fatalf("formats=%d sessions=%d err=%v", formats, sessions, err)
	}
}

func TestFileFailureAndSizeLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := recording.Target{Root: root}
	blocked := filepath.Join(root, "existing")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"on", "off"} {
		open, err := target.Recorder(map[string]string{"EXPECT_RECORD": "on", "EXPECT_RECORD_DIR": blocked, "EXPECT_RECORD_REQUIRED": required})
		if err != nil {
			t.Fatal(err)
		}
		if required == "on" {
			if _, err := open("peer"); !errors.Is(err, recording.ErrWrite) {
				t.Fatalf("required recording accepted invalid path: %v", err)
			}
		} else {
			write(t, open)
		}
	}
	open, err := target.Recorder(map[string]string{"EXPECT_RECORD": "on", "EXPECT_RECORD_MAX_SIZE": "1"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := open("peer")
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.Received(bytes.Repeat([]byte("x"), 1<<20)), s.Received([]byte("after-limit")), s.Close()); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, "expect", "*", "*"))
	if err != nil || len(paths) != 2 {
		t.Fatalf("files=%v err=%v", paths, err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil || len(data) > 1<<20 || bytes.Count(data, []byte("truncated")) != 1 || bytes.Contains(data, []byte("after-limit")) {
			t.Fatalf("invalid truncation: %v %d", err, len(data))
		}
	}
}

func TestRetentionIsolatedFromOlderLayouts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const day = "2000-01-01"
	const name = "peer_120000_ABCDEFGHIJKLMNOPQRSTUVWXYZ.log"
	old := filepath.Join(root, day, name)
	expired := filepath.Join(root, "v2", day, name)
	unrelated := filepath.Join(root, "v2", day, "unrelated.log")
	for _, path := range []string{old, expired, unrelated} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	open, err := (recording.Target{}).Recorder(map[string]string{"EXPECT_RECORD": "on", "EXPECT_RECORD_DIR": root, "EXPECT_RECORD_REQUIRED": "on"})
	if err != nil {
		t.Fatal(err)
	}
	write(t, open)
	if _, err := os.Stat(expired); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expired v1 transcript retained")
	}
	for _, path := range []string{old, unrelated} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "fixture" {
			t.Fatal("retention touched unrelated data")
		}
	}
}
