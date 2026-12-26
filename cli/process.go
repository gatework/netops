package cli

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gatework/netops/bootstrap"
	"github.com/gatework/netops/term"
)

// RunProcess runs a foreground command with signal cancellation and restores
// the terminal before returning the process exit code.
func RunProcess(run func(context.Context) int) int {
	// Keep a broken stdout pipe on the normal write-error path. Stopping
	// notification restores the caller's signal handling after this run.
	brokenPipe := make(chan os.Signal, 1)
	signal.Notify(brokenPipe, syscall.SIGPIPE)
	defer signal.Stop(brokenPipe)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runLogged(ctx, os.Stderr, os.Getenv("GATEWORK_LOG_LEVEL"), func(ctx context.Context) int { return term.RunQuiet(ctx, os.Stdin, os.Stderr, run) })
}

type processKey struct{}

// Only a process entry point enables logging. Linked providers run in
// process too, so emit one completion after output and terminal cleanup.
func runLogged(ctx context.Context, diag io.Writer, level string, run func(context.Context) int) int {
	log, err := bootstrap.OperationLogger(diag, level)
	if err != nil {
		_, _ = fmt.Fprintln(diag, "GATEWORK_LOG_LEVEL 仅允许 off、debug、info、warn 或 error")
		return term.ExitUsage
	}
	if !log.Enabled(ctx, slog.LevelError) {
		return run(ctx)
	}
	var operation atomic.Pointer[string]
	start := time.Now()
	code := run(context.WithValue(ctx, processKey{}, &operation))
	name := "cli"
	if id := operation.Load(); id != nil {
		name = *id
	}
	module, _, _ := strings.Cut(name, ".")
	severity := slog.LevelInfo
	switch code {
	case term.ExitError, term.ExitUndecided:
		severity = slog.LevelError
	case term.ExitUsage, term.ExitInterrupted:
		severity = slog.LevelWarn
	}
	log.LogAttrs(context.WithoutCancel(ctx), severity, "operation",
		slog.String("request_id", rand.Text()), slog.String("module", module), slog.String("operation", name),
		slog.String("stage", "finished"), slog.String("status", term.OutcomeStatus(code)),
		slog.Int("code", code), slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	return code
}

func recordCommand(ctx context.Context, path string) {
	if dest, ok := ctx.Value(processKey{}).(*atomic.Pointer[string]); ok {
		name := strings.ReplaceAll(path, " ", ".")
		dest.Store(&name)
	}
}
