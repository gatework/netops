package bootstrap

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// InitCommand returns a copyable command only for an absent managed file.
// Never suggest initialization for unreadable or malformed configurations.
func InitCommand(err error) string {
	if e, ok := errors.AsType[*missingProjectError](err); ok {
		return e.command
	}
	return ""
}

type missingProjectError struct {
	cause   error
	command string
}

func (e *missingProjectError) Error() string { return e.cause.Error() + "，请运行 " + e.command }
func (e *missingProjectError) Unwrap() error { return e.cause }
func missingSettings(field, env string) error {
	command := "netops settings init"
	if environmentName.MatchString(env) {
		command += " --environment " + env
	}
	return &missingProjectError{fmt.Errorf("%w: %w，缺少配置", ErrConfig, FieldError(field)), command}
}

// ProcessOptions contains only the parsed startup options. The caller owns
// the command tree, so startup never has to guess which flags take values.
type ProcessOptions struct {
	Command        string
	Environment    string
	EnvironmentSet bool
	Acquisition    bool
}

// Start binds a native executable before constructing any runtime.
// Libraries and request handlers use the injected Env and never call it.
func (o ProcessOptions) Start(app string) error {
	_, err := o.StartContext(context.Background(), app)
	return err
}

// StartContext binds the executable once. All later reads for this layout,
// including process logging, use the same validated root settings.
func (o ProcessOptions) StartContext(ctx context.Context, app string) (context.Context, error) {
	home, _ := os.UserHomeDir()
	e := Env{App: app, Home: home, Environ: Environ(os.Environ())}
	l, err := ResolveLayout(e)
	if err != nil {
		return ctx, err
	}
	if !environmentName.MatchString(app) || app == "shared" {
		return ctx, FieldError("module")
	}
	if err = os.Setenv("GATEWORK_HOME", l.Root()); err != nil {
		return ctx, err
	}
	if err = os.Setenv("GATEWORK_MODULE", app); err != nil {
		return ctx, err
	}
	cmd := o.Command
	if cmd == "help" || cmd == "version" || cmd == "" && app != "net-mcp" {
		return ctx, nil
	}
	env := e.Environ["GATEWORK_ENVIRONMENT"]
	if o.EnvironmentSet {
		env = o.Environment
	}
	if (o.EnvironmentSet || env != "") && !environmentName.MatchString(env) {
		return ctx, FieldError("environment")
	}
	s, err := l.processSettings(ctx, cmd, e)
	if err != nil {
		return ctx, projectError(err, env)
	}
	if s.Version == LayoutVersion {
		ctx = WithRootSettings(ctx, l, s)
	}
	// Only new installations start in prd. Preview and initialization must
	// agree on the implicit "default" of an existing layout.
	if (cmd == "settings.init" || cmd == "settings.defaults") && env == "" && s.Version == 0 {
		env = "prd"
	}
	if env == "" && s.DefaultEnvironment != "default" {
		env = s.DefaultEnvironment
	}
	if !preview(cmd) {
		if o.Acquisition {
			cmd = "collect"
		}
		if ctx, err = l.preflight(ctx, app, cmd, env); err != nil {
			return ctx, err
		}
	}
	if env != "" {
		if err = os.Setenv("GATEWORK_ENVIRONMENT", env); err != nil {
			return ctx, err
		}
	}
	level := cmp.Or(e.Environ["GATEWORK_LOG_LEVEL"], s.Logging.Level)
	if level == "" && s.Logging.File.Enabled {
		level = "info"
	}
	if level != "" {
		return ctx, os.Setenv("GATEWORK_LOG_LEVEL", level)
	}
	return ctx, nil
}

func projectError(err error, env string) error {
	if InitCommand(err) != "" && env != "" {
		return missingSettings("gatework.yml", env)
	}
	return err
}

func preview(cmd string) bool {
	switch cmd {
	case "settings.paths", "settings.doctor", "settings.migrate", "settings.init", "settings.defaults":
		return true
	}
	return false
}

func (l Layout) processSettings(ctx context.Context, cmd string, e Env) (RootSettings, error) {
	if !preview(cmd) {
		for _, key := range []string{"GATEWORK_CONFIG_HOME", "GATEWORK_DATA_HOME", "GATEWORK_COLLECTIONS_DIR", "GATEWORK_LEASES_DIR", "WIRELESS_CACHE", "NETOPS_DIRECTORY", "EXPECT_RECORD_DIR"} {
			if e.Environ[key] != "" {
				return RootSettings{}, fmt.Errorf("%w: %w 已停用，请执行 netops settings migrate --from-config DIR --dry-run", ErrConfig, FieldError(key))
			}
		}
	}
	s, err := l.Read(ctx)
	switch {
	case err == nil:
		return s, nil
	case errors.Is(err, fs.ErrNotExist) && !preview(cmd):
		if entries, readErr := os.ReadDir(l.root); readErr == nil && len(entries) > 0 {
			return RootSettings{}, fmt.Errorf("%w: %w，旧配置或未知目录，请先运行 netops settings migrate --from-config DIR --dry-run", ErrConfig, FieldError("layout_version"))
		} else if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
			return RootSettings{}, fmt.Errorf("%w: %w，请检查目录权限", ErrConfig, FieldError("GATEWORK_HOME"))
		}
		return RootSettings{}, missingSettings("gatework.yml", "")
	case preview(cmd):
		return RootSettings{}, nil
	default:
		if _, ok := errors.AsType[FieldError](err); ok {
			return RootSettings{}, err
		}
		return RootSettings{}, fmt.Errorf("%w: %w，请检查目录权限。新目录请执行 netops settings init，旧配置请先预览迁移", ErrConfig, FieldError("gatework.yml"))
	}
}

type environmentSnapshotKey struct{}
type environmentSnapshot struct {
	file string
	body []byte
}

func (l Layout) preflight(ctx context.Context, app, cmd, env string) (context.Context, error) {
	name := cmp.Or(env, "default")
	if err := l.CheckEnvironment(name); err != nil {
		return ctx, err
	}
	if err := l.CheckModule(name, app); err != nil {
		return ctx, err
	}
	// A foreground collection requires an actual environment, including
	// when the root selects "default". Keep service requests independent.
	collect := cmd == "collect" || cmd == "watch" || cmd == "backup.run" || cmd == "exec.run" ||
		cmd == "backup.remote" || cmd == "backup.tftp" || cmd == "cache.refresh" || strings.HasSuffix(cmd, ".retry-submit")
	if (strings.HasPrefix(cmd, "settings.") && cmd != "settings.show" && cmd != "settings.explain" && cmd != "settings.diff") || env == "" && !collect {
		return ctx, nil
	}
	p, _ := l.Environment(name)
	file := filepath.Join(p.Config(), "environment.yml")
	if err := CheckManagedPath(l.root, file); err != nil {
		return ctx, err
	}
	if !collect {
		return ctx, l.RequireEnvironment(name)
	}
	body, _, err := ReadFile(ctx, file, false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ctx, missingSettings("environment", name)
		}
		return ctx, fmt.Errorf("%w: %w，无法读取 config/environment.yml，请检查权限: %w", ErrConfig, FieldError("environment"), err)
	}
	return context.WithValue(ctx, environmentSnapshotKey{}, environmentSnapshot{file, body}), nil
}
