package bootstrap

import (
	"fmt"
	"path/filepath"

	"github.com/gatework/netops/v2/internal/layout"
)

// StoragePaths separates the live cache, immutable snapshots and configuration archive.
type StoragePaths = layout.StoragePaths

// Storage returns explicit storage paths for a managed environment. Profiles
// supplied directly by standalone SDK callers retain the v2 cache contract.
func (e Environment) Storage() StoragePaths {
	if e.Paths.Dir != "" {
		return e.Paths.Storage()
	}
	return layout.LegacyStorage(e.CacheDir)
}

// StorageProfile resolves storage without opening inventory or credentials.
// It also supports offline access when no optional profile exists.
func (e Env) StorageProfile(name string) (Environment, error) {
	if !environmentName.MatchString(name) {
		return Environment{}, FieldError("environment")
	}
	if !e.Managed() {
		dir := e.EnvironmentDir(name)
		if dir == "" {
			return Environment{}, fmt.Errorf("%w: environment requires a data directory", ErrConfig)
		}
		return Environment{Name: name, CacheDir: filepath.Join(dir, "cache")}, nil
	}
	l, err := ResolveLayout(e)
	if err != nil {
		return Environment{}, err
	}
	p, err := l.Environment(name)
	if err != nil {
		return Environment{}, err
	}
	return Environment{Name: name, Paths: p, CacheDir: p.SharedCache()}, nil
}
