package bootstrap

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

// ProcessLogger owns an optional private rotating stream for this process.
// Long-running services without a CLI command use the default options.
func ProcessLogger(w io.Writer, app, level string) (*slog.Logger, func(), error) {
	return ProcessOptions{}.Logger(w, app, level)
}

// Logger shares the command identity parsed for Start. Settings diagnostics
// and previews must never create files, regardless of flag placement.
func (o ProcessOptions) Logger(w io.Writer, app, level string) (*slog.Logger, func(), error) {
	return o.LoggerContext(context.Background(), w, app, level)
}

// LoggerContext reuses the invocation snapshot bound by StartContext.
func (o ProcessOptions) LoggerContext(ctx context.Context, w io.Writer, app, level string) (*slog.Logger, func(), error) {
	nop := func() {}
	log, err := OperationLogger(w, level)
	if err != nil {
		return nil, nop, fmt.Errorf("%w: %w", err, FieldError("GATEWORK_LOG_LEVEL"))
	}
	if !log.Enabled(ctx, slog.LevelError) || os.Getenv("GATEWORK_HOME") == "" {
		return log, nop, nil
	}
	var severity slog.Level
	if err = severity.UnmarshalText([]byte(level)); err != nil {
		return nil, nop, err
	}
	e := Env{App: app, Environ: Environ(os.Environ())}
	logger := func(dest io.Writer) *slog.Logger {
		return slog.New(slog.NewJSONHandler(dest, &slog.HandlerOptions{Level: severity, ReplaceAttr: publicAttribute})).With("environment", e.EnvironmentName(nil))
	}
	log = logger(w)
	group, _, _ := strings.Cut(o.Command, ".")
	if app == "" || group == "settings" || group == "config" || group == "version" || group == "help" {
		return log, nop, nil
	}
	l, err := ResolveLayout(e)
	if err != nil {
		return log, nop, err
	}
	s, err := l.Read(ctx)
	if err != nil {
		return log, nop, err
	}
	if !s.Logging.File.Enabled {
		return log, nop, nil
	}
	m := e.Paths("")
	if m.Dir == "" {
		return log, nop, FieldError("module")
	}
	f := s.Logging.File
	// Open on the first accepted record. Successful short-lived commands at
	// warn/error level should not leave an empty stream per invocation.
	writer := &diagnosticWriter{stderr: w, open: func() (io.WriteCloser, error) {
		return newLogFile(l, m.Logs(), f.Size, f.Age, f.Backups)
	}}
	return logger(writer), writer.close, nil
}

// Never unlink the active file of an idle, long-lived service. A reused
// process ID can only postpone cleanup until the next sweep.
func activeLog(name string) bool {
	part, _, ok := strings.Cut(strings.TrimPrefix(name, "diagnostic-"), "-")
	pid, err := strconv.Atoi(part)
	if !ok || err != nil || pid < 1 {
		return true
	}
	return syscall.Kill(pid, 0) != syscall.ESRCH
}

func newLogFile(l Layout, dir string, size, age, backups int) (*lumberjack.Logger, error) {
	if err := CheckManagedPath(l.root, dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	d, err := os.Stat(dir)
	if err != nil || d.Mode().Perm()&0077 != 0 {
		return nil, FieldError("logs")
	}
	// Under a private directory, each process owns a separate rotation chain.
	cutoff := time.Now().AddDate(0, 0, -age)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), "diagnostic-") || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		if st, err := entry.Info(); err == nil && st.ModTime().Before(cutoff) && !activeLog(entry.Name()) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
	file, err := os.CreateTemp(dir, fmt.Sprintf("diagnostic-%d-*.jsonl", os.Getpid()))
	if err != nil {
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	return &lumberjack.Logger{Filename: file.Name(), MaxSize: size, MaxAge: age, MaxBackups: backups}, nil
}

type diagnosticWriter struct {
	mu     sync.Mutex
	stderr io.Writer
	open   func() (io.WriteCloser, error)
	file   io.WriteCloser
}

func (w *diagnosticWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.stderr.Write(p)
	if w.open != nil {
		file, openErr := w.open()
		w.open = nil
		if openErr != nil {
			_, _ = fmt.Fprintln(w.stderr, "Gatework: 无法创建诊断日志，继续使用 stderr")
			return n, err
		}
		w.file = file
	}
	if w.file != nil {
		if _, writeErr := w.file.Write(p); writeErr != nil {
			_, _ = fmt.Fprintln(w.stderr, "Gatework: 诊断日志写入失败，继续使用 stderr")
			w.closeFile()
		}
	}
	return n, err
}

func (w *diagnosticWriter) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.open = nil
	w.closeFile()
}

func (w *diagnosticWriter) closeFile() {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
}

// publicAttribute keeps the rotating stream and stderr free of raw payloads,
// tokens, account names and filesystem paths. The independent audit retains identity.
func publicAttribute(_ []string, a slog.Attr) slog.Attr {
	switch a.Key {
	case slog.TimeKey, slog.LevelKey, slog.MessageKey, "environment", "module", "operation", "request_id", "operation_id", "execution_id", "stage", "status", "duration", "duration_ms", "delivery_failed", "code", "exit_code", "failure_code", "reason", "endpoints", "auth_us", "policy_us", "view_us", "native_us", "result_us", "audit_us", "audit_wait_us", "audit_commit_us":
		return a
	}
	return slog.Attr{}
}
