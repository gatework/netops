package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/term"
)

// RunProcess runs a foreground command with signal cancellation and restores
// the terminal before returning the process exit code.
func RunProcess(run func(context.Context) int) int {
	return RunCommandProcess(nil, run)
}

// RunCommandProcess also recognizes command-specific flag values when
// process configuration fails before Cobra starts. The factory is lazy.
func RunCommandProcess(commands func() *cobra.Command, run func(context.Context) int) int {
	return RunBoundCommandProcess(commands, nil, run)
}

// RunBoundCommandProcess also binds a variant-specific result schema for
// startup failures. bind must only inspect parsed flags and annotate the
// disposable command. It must not run preflight, read settings or perform I/O.
func RunBoundCommandProcess(commands func() *cobra.Command, bind func(*cobra.Command), run func(context.Context) int) int {
	// Keep a broken stdout pipe on the normal write-error path. Stopping
	// notification restores the caller's signal handling after this run.
	brokenPipe := make(chan os.Signal, 1)
	signal.Notify(brokenPipe, syscall.SIGPIPE)
	defer signal.Stop(brokenPipe)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = term.WithRequest(ctx)
	level := os.Getenv("GATEWORK_LOG_LEVEL")
	if _, err := bootstrap.OperationLogger(io.Discard, level); err != nil {
		root := &cobra.Command{}
		if commands != nil {
			root = commands()
		}
		if !MachineOutput(root, os.Args[1:]) {
			_, _ = fmt.Fprintln(os.Stderr, invalidLogLevel)
			return term.ExitUsage
		}
		output := term.NewCommandOutput(os.Stdout)
		output.SetRequestID(term.RequestID(ctx))
		output.Failure(startupSchema(root, os.Args[1:], bind), term.Issue{Code: "invalid_config", Field: "GATEWORK_LOG_LEVEL"})
		code := term.ExitUsage
		output.Finish(&code)
		return code
	}
	return runLogged(ctx, os.Stderr, level, func(ctx context.Context) int { return term.RunQuiet(ctx, os.Stdin, os.Stderr, run) })
}

// Identify the requested operation even when process logging is invalid.
// Only inspect the disposable Cobra tree. Never execute pre-run hooks.
func startupSchema(root *cobra.Command, args []string, bind func(*cobra.Command)) string {
	if root.Name() == "" {
		return filepath.Base(os.Args[0]) + ".settings.v1"
	}
	cmd, rest, err := root.Find(args)
	if err != nil || cmd == nil {
		return root.Name() + ".v1"
	}
	if !cmd.DisableFlagParsing {
		// A partial parse keeps the action preceding a malformed flag.
		_ = cmd.ParseFlags(rest)
		if version, _ := cmd.Flags().GetBool("version"); version && cmd == root {
			return root.Name() + ".version.v1"
		}
	}
	if bind != nil {
		bind(cmd)
	}
	return resultSchema(cmd)
}

const invalidLogLevel = "GATEWORK_LOG_LEVEL 仅允许 off、debug、info、warn 或 error"

type processKey struct{}
type commandRecord struct {
	name   string
	output *term.CommandOutput
}

type loggerKey struct{}

// OperationLogger provides the process logger without changing the global
// slog default. Linked tools can rely on their transport for diagnostics.
func OperationLogger(ctx context.Context) *slog.Logger {
	if logger, ok := ctx.Value(loggerKey{}).(*slog.Logger); ok {
		return logger
	}
	return slog.New(slog.DiscardHandler)
}

// Only a process entry point enables logging. Linked providers run in
// process too, so emit one completion after output and terminal cleanup.
func runLogged(ctx context.Context, diag io.Writer, level string, run func(context.Context) int) int {
	ctx = term.WithRequest(ctx)
	log, err := bootstrap.OperationLogger(diag, level)
	if err != nil {
		_, _ = fmt.Fprintln(diag, invalidLogLevel)
		return term.ExitUsage
	}
	if !log.Enabled(ctx, slog.LevelError) {
		return run(ctx)
	}
	var operation atomic.Pointer[commandRecord]
	start := time.Now()
	ctx = context.WithValue(ctx, loggerKey{}, log.With("request_id", term.RequestID(ctx)))
	code := run(context.WithValue(ctx, processKey{}, &operation))
	name := "cli"
	status := term.OutcomeStatus(code)
	var lost bool
	if record := operation.Load(); record != nil {
		name = record.name
		if record.output != nil {
			if final := record.output.FinalStatus(); final != "" {
				status = final
			}
			lost = record.output.DeliveryFailed()
		}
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
		slog.String("request_id", term.RequestID(ctx)), slog.String("module", module), slog.String("operation", name),
		slog.String("stage", "finished"), slog.String("status", status), slog.Bool("delivery_failed", lost),
		slog.Int("code", code), slog.Int64("duration_ms", time.Since(start).Milliseconds()))
	return code
}

func recordCommand(ctx context.Context, name string, output *term.CommandOutput) {
	if dest, ok := ctx.Value(processKey{}).(*atomic.Pointer[commandRecord]); ok {
		dest.Store(&commandRecord{name, output})
	}
}
