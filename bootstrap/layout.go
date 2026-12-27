package bootstrap

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/gatework/netops/v2/internal/layout"
)

// LayoutVersion versions managed directories independently of Go and SQL schemas.
const LayoutVersion = 3

// Layout identifies an installation. ResolveLayout does not create or read files.
type Layout struct{ root string }

// EnvironmentPaths identifies an environment after validating its name.
type EnvironmentPaths struct{ layout.Environment }

// ModulePaths binds one module to an environment. Only the purpose-specific
// methods are needed to open a store.
type ModulePaths = layout.Module

// ResolveLayout resolves the absolute installation root without file access.
func ResolveLayout(e Env) (Layout, error) {
	root := e.Environ["GATEWORK_HOME"]
	if root == "" || root == "~" || strings.HasPrefix(root, "~/") {
		if !filepath.IsAbs(e.Home) {
			return Layout{}, fmt.Errorf("%w: set GATEWORK_HOME", ErrConfig)
		}
		root = ResolvePath(cmp.Or(root, "~/"+ConfigHome), ".", e.Home)
	}
	if !filepath.IsAbs(root) || filepath.Dir(filepath.Clean(root)) == filepath.Clean(root) {
		return Layout{}, FieldError("GATEWORK_HOME")
	}
	return Layout{filepath.Clean(root)}, nil
}

// Root returns the directory named by GATEWORK_HOME.
func (l Layout) Root() string { return l.root }

// ConfigFile returns the settings document path.
func (l Layout) ConfigFile() string { return filepath.Join(l.root, "gatework.yml") }

// LeaseRoot is passed to store/lease, which owns the leases/ subdirectory.
func (l Layout) LeaseRoot() string { return filepath.Join(l.root, "shared") }

// Environment selects a validated environment name.
func (l Layout) Environment(name string) (EnvironmentPaths, error) {
	if l.root == "" || !environmentName.MatchString(name) {
		return EnvironmentPaths{}, FieldError("environment")
	}
	return EnvironmentPaths{layout.Environment{Dir: filepath.Join(l.root, "environments", name)}}, nil
}

// Module selects a validated application name.
func (p EnvironmentPaths) Module(name string) (ModulePaths, error) {
	if p.Dir == "" || !environmentName.MatchString(name) || name == "shared" {
		return ModulePaths{}, FieldError("module")
	}
	return ModulePaths{Environment: p.Environment, Name: name}, nil
}

// Managed reports whether this invocation opted into the single-root layout.
// Native binaries set GATEWORK_HOME at startup. Legacy SDK users do not.
func (e Env) Managed() bool { return e.Environ["GATEWORK_HOME"] != "" }

// Paths is for adapters with a validated, fixed application name.
func (e Env) Paths(name string) ModulePaths {
	l, err := ResolveLayout(e)
	if err != nil {
		return ModulePaths{}
	}
	p, err := l.Environment(cmp.Or(name, e.Environ["GATEWORK_ENVIRONMENT"], "default"))
	if err != nil {
		return ModulePaths{}
	}
	m, _ := p.Module(e.App)
	return m
}

// ManagedKnownHosts prevents the transport from falling back to a user's SSH
// directory. Validate policy first: replace requires an explicit trust file.
func (e Env) ManagedKnownHosts(path string) (string, error) {
	if !e.Managed() {
		return path, nil
	}
	return e.knownHosts(e.ConfigDir(), path)
}

func (e Env) knownHosts(config, path string) (string, error) {
	path = cmp.Or(path, filepath.Join(config, "known_hosts"))
	if err := e.checkUnder(config, path); err != nil {
		return "", err
	}
	if err := checkPathType(path, false); err != nil {
		return "", err
	}
	return path, nil
}

// CheckPath verifies an already resolved reference under the selected environment.
func (e Env) CheckPath(path string) error { return e.checkUnder(e.EnvironmentDir(""), path) }

// CheckConfigPath restricts references to the selected configuration directory.
func (e Env) CheckConfigPath(path string) error { return e.checkUnder(e.ConfigDir(), path) }
func (e Env) checkUnder(dir, path string) error {
	if !e.Managed() || path == "" {
		return nil
	}
	if dir == "" || !filepath.IsAbs(path) {
		return FieldError("path")
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("%w: path outside managed directory", ErrConfig)
	}
	return CheckManagedPath(e.DataRoot(), path)
}

// CheckManagedPath rejects escapes, symlinks and non-directory ancestors even
// for not-yet-created destinations. No operation follows an existing link.
func CheckManagedPath(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsAbs(root) || !filepath.IsLocal(rel) {
		return FieldError("path")
	}
	current := root
	for _, part := range append([]string{"."}, strings.Split(rel, string(filepath.Separator))...) {
		current = filepath.Join(current, part)
		st, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() && (current != path || !st.Mode().IsRegular()) {
			return fmt.Errorf("%w: unsafe managed path", ErrConfig)
		}
	}
	return nil
}

// TempDir resolves managed collector staging. Standalone SDK callers keep
// the system temporary directory unless they supply their own.
func (e Env) TempDir(name string) string {
	if !e.Managed() {
		return ""
	}
	dir := e.Paths(name).Run()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "tmp")
}

// DatabaseTarget is the explicit database file for managed callers. Older
// consumers still supply their versioned directory to store/environment.
func (e Env) DatabaseTarget(name string) string {
	if !e.Managed() {
		return e.DataRoot()
	}
	dir := e.EnvironmentDir(name)
	if dir == "" {
		return ""
	}
	return (layout.Environment{Dir: dir}).Database()
}
