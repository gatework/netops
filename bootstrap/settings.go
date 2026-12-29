package bootstrap

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FieldError names an invalid configuration field without exposing its value.
// Callers must use a fixed schema field name, never a value from the document.
type FieldError string

func (f FieldError) Error() string { return "设置字段无效：" + string(f) }

// Unwrap gives the common CLI the same classification for a bare
// field error and for one returned by a schema decoder.
func (FieldError) Unwrap() error { return ErrConfig }

// SettingsFile identifies the YAML document selected for an invocation.
type SettingsFile struct {
	Path   string
	Source string
	Body   []byte
}

// Resolve the file link without rewriting parent paths such as /var on
// macOS. Non-linked settings retain the absolute spelling their owner chose.
func documentPath(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return filepath.EvalSymlinks(path)
	}
	return path, nil
}

// ReadSettings selects one document. A path supplied by a flag or the
// environment must exist. Automatic discovery permits an absent document.
func (e Env) ReadSettings(ctx context.Context, explicit string, disabled bool) (SettingsFile, error) {
	if e.Managed() {
		l, err := ResolveLayout(e)
		if err != nil {
			return SettingsFile{}, err
		}
		if err = l.CheckModule(e.EnvironmentName(nil), e.App); err != nil {
			return SettingsFile{}, err
		}
	}
	if disabled {
		if explicit != "" {
			return SettingsFile{}, fmt.Errorf("%w: --settings conflicts with --no-settings", ErrConfig)
		}
		return SettingsFile{}, nil
	}
	if e.Managed() {
		if e.Environ[strings.ToUpper(e.App)+"_CONFIG"] != "" {
			return SettingsFile{}, FieldError(strings.ToUpper(e.App) + "_CONFIG")
		}
		path, source := e.ConfigPath(), "home"
		if explicit != "" {
			path, source = ResolvePath(explicit, ".", e.Home), "flag"
		}
		if err := e.CheckConfigPath(path); err != nil {
			return SettingsFile{}, err
		}
		body, ok, err := ReadFile(ctx, path, explicit == "")
		if err != nil || !ok {
			return SettingsFile{}, err
		}
		if err = CheckModuleSettings(body); err != nil {
			return SettingsFile{}, err
		}
		return SettingsFile{Path: path, Source: source, Body: body}, nil
	}
	path, source := explicit, "flag"
	if path == "" {
		path = e.Environ[strings.ToUpper(e.App)+"_CONFIG"]
		source = "environment"
	}
	required := path != ""
	if required {
		path = ResolvePath(path, ".", e.Home)
	} else {
		path = e.Discover()
		if path == "" {
			return SettingsFile{}, nil
		}
		source = "cwd"
		if path == e.ConfigPath() {
			source = "home"
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return SettingsFile{}, err
	}
	abs, err = documentPath(abs)
	if err != nil {
		return SettingsFile{}, err
	}
	body, _, err := ReadFile(ctx, abs, false)
	if err != nil {
		return SettingsFile{}, fmt.Errorf("bootstrap: read %s: %w", abs, err)
	}
	return SettingsFile{Path: abs, Source: source, Body: body}, nil
}

// SkipCredentialDiscovery translates --no-settings for credential adapters.
// A managed environment owns secrets/devices.env independently of module YAML.
// Legacy SDK discovery still uses .env beside the optional tool settings.
func (e Env) SkipCredentialDiscovery(noSettings bool) bool {
	return noSettings && !e.Managed()
}

// LoadCredentials reads explicit or discovered credentials. Process variables
// take precedence. Set disabled for already resolved credentials, or pass the
// result of SkipCredentialDiscovery when handling --no-settings.
func (e Env) LoadCredentials(ctx context.Context, settingsPath, explicit string, disabled bool) (map[string]string, error) {
	if disabled {
		settingsPath = ""
	} else if settingsPath == "" {
		settingsPath = e.ConfigPath()
	}
	return LoadEnv(ctx, ResolvePath(explicit, ".", e.Home), settingsPath, e.Environ)
}
