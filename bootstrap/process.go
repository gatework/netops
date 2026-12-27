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

// ProcessOptions contains only the parsed startup options. The caller owns
// the command tree, so startup never has to guess which flags take values.
type ProcessOptions struct {
	Command        string
	Environment    string
	EnvironmentSet bool
}

// Start binds a native executable before constructing any runtime.
// Libraries and request handlers use the injected Env and never call it.
func (o ProcessOptions) Start(app string) error {
	home, _ := os.UserHomeDir()
	e := Env{App: app, Home: home, Environ: Environ(os.Environ())}
	l, err := ResolveLayout(e)
	if err != nil {
		return err
	}
	if !environmentName.MatchString(app) || app == "shared" {
		return FieldError("module")
	}
	if err = os.Setenv("GATEWORK_HOME", l.Root()); err != nil {
		return err
	}
	if err = os.Setenv("GATEWORK_MODULE", app); err != nil {
		return err
	}
	cmd := o.Command
	if cmd == "help" || cmd == "version" || cmd == "" && app != "net-mcp" {
		return nil
	}
	env := e.Environ["GATEWORK_ENVIRONMENT"]
	if o.EnvironmentSet {
		env = o.Environment
	}
	if (o.EnvironmentSet || env != "") && !environmentName.MatchString(env) {
		return FieldError("environment")
	}
	s, err := l.processSettings(cmd, e)
	if err != nil {
		return err
	}
	if env == "" && s.DefaultEnvironment != "default" {
		env = s.DefaultEnvironment
	}
	if !preview(cmd) {
		if err = l.preflight(app, cmd, env); err != nil {
			return err
		}
	}
	if env != "" {
		if err = os.Setenv("GATEWORK_ENVIRONMENT", env); err != nil {
			return err
		}
	}
	level := cmp.Or(e.Environ["GATEWORK_LOG_LEVEL"], s.Logging.Level)
	if level == "" && s.Logging.File.Enabled {
		level = "info"
	}
	if level != "" {
		return os.Setenv("GATEWORK_LOG_LEVEL", level)
	}
	return nil
}

func preview(cmd string) bool {
	switch cmd {
	case "settings.paths", "settings.doctor", "settings.migrate", "settings.init", "settings.defaults":
		return true
	}
	return false
}

func (l Layout) processSettings(cmd string, e Env) (RootSettings, error) {
	if !preview(cmd) {
		for _, key := range []string{"GATEWORK_CONFIG_HOME", "GATEWORK_DATA_HOME", "GATEWORK_COLLECTIONS_DIR", "GATEWORK_LEASES_DIR", "WIRELESS_CACHE", "NETOPS_DIRECTORY", "EXPECT_RECORD_DIR"} {
			if e.Environ[key] != "" {
				return RootSettings{}, fmt.Errorf("%w: %w 已停用，请执行 netops settings migrate --from-config DIR --dry-run", ErrConfig, FieldError(key))
			}
		}
	}
	s, err := l.Read(context.Background())
	switch {
	case err == nil:
		return s, nil
	case preview(cmd), cmd == "settings.show" && errors.Is(err, fs.ErrNotExist):
		return RootSettings{}, nil
	default:
		if _, ok := errors.AsType[FieldError](err); ok {
			return RootSettings{}, err
		}
		return RootSettings{}, fmt.Errorf("%w: %w，请检查目录权限。新目录请执行 netops settings init，旧配置请先预览迁移", ErrConfig, FieldError("gatework.yml"))
	}
}

func (l Layout) preflight(app, cmd, env string) error {
	name := cmp.Or(env, "default")
	if err := l.CheckEnvironment(name); err != nil {
		return err
	}
	if err := l.CheckModule(name, app); err != nil {
		return err
	}
	if env != "" && !strings.HasPrefix(cmd, "settings.") {
		p, _ := l.Environment(env)
		file := filepath.Join(p.Config(), "environment.yml")
		if err := CheckManagedPath(l.root, file); err != nil {
			return err
		}
		if _, err := os.Stat(file); err != nil {
			return fmt.Errorf("%w: %w，所选环境缺少 config/environment.yml", ErrConfig, FieldError("environment"))
		}
	}
	return nil
}
