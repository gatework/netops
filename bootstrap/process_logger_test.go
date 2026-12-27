package bootstrap

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

func TestManagedLogs(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"GATEWORK_HOME": root, "GATEWORK_ENVIRONMENT": "", "GATEWORK_MODULE": "", "GATEWORK_LOG_LEVEL": "", "GATEWORK_CONFIG_HOME": "", "GATEWORK_DATA_HOME": "", "GATEWORK_LEASES_DIR": "", "GATEWORK_COLLECTIONS_DIR": "", "WIRELESS_CACHE": "", "EXPECT_RECORD_DIR": "", "NETOPS_DIRECTORY": ""} {
		t.Setenv(k, v)
	}
	initRoot := func(contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "gatework.yml"), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	initRoot("layout_version: 99\n")
	if err := (ProcessOptions{Command: "summary"}).Start("wireless"); err == nil {
		t.Fatal("unknown layout")
	}
	initRoot("layout_version: 3\nlogging:\n  file: {enabled: true, max_size_mb: 1}\n")
	if err := (ProcessOptions{Command: "summary"}).Start("wireless"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "environments", "default", "logs", "wireless")
	quiet, stop, err := ProcessLogger(io.Discard, "wireless", "warn")
	if err != nil {
		t.Fatal(err)
	}
	quiet.Info("filtered")
	stop()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("filtered events created files")
	}
	var out bytes.Buffer
	logger, done, err := ProcessLogger(&out, "wireless", os.Getenv("GATEWORK_LOG_LEVEL"))
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("operation", "module", "wireless", "token", "secret-123", "raw", "never-print")
	done()
	if !json.Valid(out.Bytes()) || strings.Contains(out.String(), "secret-123") || strings.Contains(out.String(), "never-print") {
		t.Fatal("invalid or unsafe diagnostics")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil || !bytes.Equal(body, out.Bytes()) {
		t.Fatal("file and stderr disagree")
	}
	info, err := entries[0].Info()
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("public log")
	}
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	if err = (ProcessOptions{Command: "summary"}).Start("wireless"); err == nil {
		t.Fatal("old root accepted")
	}
}

func TestDiagnosticWriteFailureIsReportedOnce(t *testing.T) {
	var out bytes.Buffer
	w := diagnosticWriter{stderr: &out, file: brokenLog{}}
	for range 2 {
		if _, err := w.Write([]byte("safe\n")); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Count(out.String(), "safe") != 2 || strings.Count(out.String(), "stderr") != 1 {
		t.Fatal("unexpected fallback")
	}
}

func TestDiagnosticWriterConcurrentFallback(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	opens := 0
	w := &diagnosticWriter{stderr: &out, open: func() (io.WriteCloser, error) {
		opens++
		return nil, os.ErrPermission
	}}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() { _, _ = w.Write([]byte("event\n")) })
	}
	wg.Wait()
	w.close()
	if opens != 1 || strings.Count(out.String(), "event") != 32 || strings.Count(out.String(), "stderr") != 1 {
		t.Fatal("concurrent fallback lost an event or retried a failed stream")
	}
}

type brokenLog struct{}

func (brokenLog) Close() error { return nil }

func (brokenLog) Write([]byte) (int, error) { return 0, os.ErrPermission }

func TestIndependentRotation(t *testing.T) {
	root := t.TempDir()
	l := Layout{root: root}
	dir := filepath.Join(root, "logs")
	open := func() *lumberjack.Logger {
		t.Helper()
		w, err := newLogFile(l, dir, 1, 1, 3)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = w.Close() })
		return w
	}
	first := open()
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(first.Filename, old, old); err != nil {
		t.Fatal(err)
	}
	second := open()
	if _, err := os.Stat(first.Filename); err != nil || first.Filename == second.Filename {
		t.Fatal("active log was removed or reused")
	}
	line := bytes.Repeat([]byte("x"), 600*1024)
	for _, f := range []*lumberjack.Logger{first, second, first, second} {
		if _, err := f.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []*lumberjack.Logger{first, second} {
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		matches, err := filepath.Glob(strings.TrimSuffix(f.Filename, ".jsonl") + "*.jsonl")
		if err != nil || len(matches) != 2 {
			t.Fatalf("log rotation: %v %v", matches, err)
		}
		for _, file := range matches {
			info, err := os.Stat(file)
			if err != nil || info.Size() != int64(len(line)) || info.Mode().Perm() != 0600 {
				t.Fatal("unexpected log file", file, err)
			}
		}
	}
}
