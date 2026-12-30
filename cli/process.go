package cli

import (
	"context"
	"errors"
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
	return RunAppProcess("", commands, bind, run)
}

// RunAppProcess is the native entry point for tools using the Gatework layout.
// SDK callers keep RunCommandProcess and their explicitly injected settings.
func RunAppProcess(app string, commands func() *cobra.Command, bind func(*cobra.Command), run func(context.Context) int) int {
	return RunAppProcessArgs(app, os.Args[1:], commands, bind, run)
}

// RunAppProcessArgs runs one native CLI invocation. Multi-domain launchers
// pass the argument tail directly without rewriting os.Args or booting twice.
func RunAppProcessArgs(app string, args []string, commands func() *cobra.Command, bind func(*cobra.Command), run func(context.Context) int) int {
	// Keep a broken stdout pipe on the normal write-error path. Stopping
	// notification restores the caller's signal handling after this run.
	brokenPipe := make(chan os.Signal, 1)
	signal.Notify(brokenPipe, syscall.SIGPIPE)
	defer signal.Stop(brokenPipe)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = term.WithRequest(ctx)
	var opts bootstrap.ProcessOptions
	if app != "" && commands != nil && DiscoveryRequest(args) {
		return Discover(ctx, commands(), args, os.Stdout, os.Stderr)
	}
	if app != "" {
		var err error
		opts, err = processOptions(commands, args)
		if err != nil {
			return startupFailure(ctx, args, commands, bind, err)
		}
		if opts.Command == "help" || opts.Command == "completion" || len(args) == 0 {
			return term.RunQuiet(ctx, os.Stdin, os.Stderr, run)
		}
		ctx, err = opts.StartContext(ctx, app)
		if err != nil {
			return startupFailure(ctx, args, commands, bind, err)
		}
	}
	if opts.Command == "collect" {
		var finish func()
		ctx, finish = publicationPipe(ctx, app)
		defer finish()
	}
	log, closeLog, err := opts.LoggerContext(ctx, os.Stderr, app, os.Getenv("GATEWORK_LOG_LEVEL"))
	if err != nil {
		return startupFailure(ctx, args, commands, bind, err)
	}
	defer closeLog()
	return withLog(ctx, log, func(ctx context.Context) int { return term.RunQuiet(ctx, os.Stdin, os.Stderr, run) })
}

// Startup failures must use the same schema as a successfully dispatched
// command. Only fixed field names may be included in a machine response.
func startupFailure(ctx context.Context, args []string, commands func() *cobra.Command, bind func(*cobra.Command), err error) int {
	root := &cobra.Command{}
	if commands != nil {
		root = commands()
	}
	if !MachineOutput(root, args) {
		_, _ = fmt.Fprintln(os.Stderr, startupDiagnostic(err))
		return term.ExitUsage
	}
	output := term.NewCommandOutput(os.Stdout)
	output.SetRequestID(term.RequestID(ctx))
	issue, ok := term.IssueOf(err)
	if !ok || !errors.Is(err, ErrUsage) {
		issue = configurationIssue(output, err)
	}
	output.Failure(startupSchema(root, args, bind), issue)
	code := term.ExitUsage
	output.Finish(&code)
	return code
}

// Collapse joined bootstrap errors into a single action. Only missing
// managed files warrant initialization. Machine issues stay independent.
func startupDiagnostic(err error) string {
	if cmd := bootstrap.InitCommand(err); cmd != "" {
		return "项目缺少配置，请运行 " + cmd
	}
	field, ok := errors.AsType[bootstrap.FieldError](err)
	if !ok {
		return err.Error()
	}
	switch field {
	case "GATEWORK_LOG_LEVEL":
		return invalidLogLevel
	case "layout_version":
		return "项目布局版本不兼容，请运行 netops settings doctor 检查迁移要求"
	case "environment":
		return "环境名称无效，请检查 --environment 和 GATEWORK_ENVIRONMENT"
	case "parallel", "collect.parallel", "collect.max_parallel":
		return "并发配置无效，请核对 collect.parallel、模块覆盖值和 collect.max_parallel，再运行 netops settings validate"
	default:
		return "配置字段无效 " + term.SingleLine(string(field)) + "，请运行 netops settings validate 检查配置"
	}
}

// ProcessOptions reads only the disposable command tree. Cobra resolves option
// arity, aliases and "--" exactly as it will for the later dispatch. No pre-run
// hooks execute here. Dispatch retains responsibility for flag syntax errors.
func ProcessOptions(commands func() *cobra.Command, args []string) bootstrap.ProcessOptions {
	opts, _ := processOptions(commands, args)
	return opts
}

// Reject explicitly excluded options before reading settings. In particular,
// an unsupported --live must never select acquisition preflight.
func processOptions(commands func() *cobra.Command, args []string) (bootstrap.ProcessOptions, error) {
	var opts bootstrap.ProcessOptions
	if len(args) == 0 {
		return opts, nil
	}
	opts.Command = "unknown"
	if commands == nil {
		return opts, nil
	}
	root := commands()
	// ExecuteC normally installs the root help command before calling Find.
	root.InitDefaultHelpCmd()
	cmd, rest, err := root.Find(args)
	if err != nil || cmd == nil || cmd.DisableFlagParsing {
		return opts, nil //nolint:nilerr // Dispatch owns unknown commands and suggestions.
	}
	if cmd != root {
		opts.Command = strings.ReplaceAll(strings.TrimPrefix(cmd.CommandPath(), root.Name()+" "), " ", ".")
	}
	cmd.InitDefaultHelpFlag()
	cmd.InitDefaultVersionFlag()
	if cmd.ParseFlags(rest) != nil {
		return opts, nil //nolint:nilerr // Keep the command's own flag error handler.
	}
	flags := cmd.Flags()
	if help, _ := flags.GetBool("help"); help {
		opts.Command = "help"
	} else if version, _ := flags.GetBool("version"); version && cmd == root {
		opts.Command = "version"
	} else if err := validateInheritedFlags(cmd); err != nil {
		return opts, err
	}
	live, _ := flags.GetBool("live")
	collect, _ := flags.GetBool("collect")
	opts.Acquisition = live || collect
	opts.EnvironmentSet = flags.Changed("environment")
	if opts.EnvironmentSet {
		opts.Environment, _ = flags.GetString("environment")
	}
	return opts, nil
}

// InvocationEnvironment selects the environment of a linked request. Bound
// services keep their own environment even when callers supply flags.
func InvocationEnvironment(commands func() *cobra.Command, args []string, bound string) string {
	if bound != "" {
		return bound
	}
	return ProcessOptions(commands, args).Environment
}

// IsNestedHelp checks a real help flag, not a flag value equal to --help.
func IsNestedHelp(commands func() *cobra.Command, args []string) bool {
	return len(args) >= 2 && ProcessOptions(commands, args).Command == "help"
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
		cmd.InitDefaultVersionFlag()
		// A partial parse keeps the action preceding a malformed flag.
		_ = cmd.ParseFlags(rest)
		if version, _ := cmd.Flags().GetBool("version"); version && cmd == root {
			return root.Name() + ".version.v1"
		}
	}
	if bind != nil {
		bind(cmd)
	}
	_, preview := outputFlags(cmd, args)
	return variantSchema(cmd, preview)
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
	return withLog(ctx, log, run)
}

func withLog(ctx context.Context, log *slog.Logger, run func(context.Context) int) int {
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
