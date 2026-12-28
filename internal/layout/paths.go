// Package layout contains the on-disk vocabulary shared by bootstrap and stores.
// All functions are lexical. Callers validate names and access before opening files.
package layout

import "path/filepath"

// Environment binds one environment directory.
type Environment struct{ Dir string }

// Module binds a producer to an environment.
type Module struct {
	Environment
	Name string
}

// Config contains public settings and the local inventory.
func (e Environment) Config() string { return join(e.Dir, "config") }

// KnownHosts binds SSH host trust to the selected environment.
func (e Environment) KnownHosts() string { return join(e.Config(), "known_hosts") }

// Secrets holds separately provisioned credentials.
func (e Environment) Secrets() string { return join(e.Dir, "secrets") }

// Artifacts is the shared boundary for user-supplied and published files.
func (e Environment) Artifacts() string { return join(e.Dir, "artifacts") }

// Database returns the environment database path.
func (e Environment) Database() string { return join(e.Dir, "data", "environment.sqlite") }

// AdmissionDir holds the local environment’s shared collector locks and job state.
func (e Environment) AdmissionDir() string { return join(e.Dir, "run", "admission") }

// SharedCache holds replaceable live observations.
func (e Environment) SharedCache() string { return join(e.Dir, "cache", "shared") }

// SharedSnapshots holds immutable, digest-addressed imports.
func (e Environment) SharedSnapshots() string { return e.data("snapshots", "shared") }

// SharedConfigurations holds archived device configurations.
func (e Environment) SharedConfigurations() string { return e.data("configurations", "shared") }

// StoragePaths separates the replaceable live cache from persistent evidence.
type StoragePaths struct {
	Cache          string
	Snapshots      string
	Configurations string
}

// Storage binds all shared stores to one environment without relying on the
// names of adjacent directories.
func (e Environment) Storage() StoragePaths {
	return StoragePaths{
		Cache:          e.SharedCache(),
		Snapshots:      e.SharedSnapshots(),
		Configurations: e.SharedConfigurations(),
	}
}

func (e Environment) data(purpose, name string) string {
	return join(e.Dir, "data", purpose, name)
}

// ConfigFile returns the settings document path.
func (m Module) ConfigFile() string { return join(m.Config(), m.Name+".yml") }

// Collections contains batches and their publication pointers.
func (m Module) Collections() string { return m.data("collections", m.Name) }

// Batches contains completed and attempted collections.
func (m Module) Batches() string { return join(m.Collections(), "batches") }

// Configurations holds a producer-specific configuration archive.
func (m Module) Configurations() string { return m.data("configurations", m.Name) }

// Observations preserves observation history independently of cache retention.
func (m Module) Observations() string { return m.data("observations", m.Name) }

// Changes binds plans, the journal, and attempt evidence to one module.
func (m Module) Changes() string { return m.data("changes", m.Name) }

// Jobs holds scheduled job history.
func (m Module) Jobs() string { return m.data("jobs", m.Name) }

// Events holds business events with their own retention policy.
func (m Module) Events() string { return m.data("events", m.Name) }

// Recordings holds standalone terminal recordings.
func (m Module) Recordings() string { return m.data("recordings", m.Name) }

// Security holds persistent authorization and audit state.
func (m Module) Security() string { return m.data("security", m.Name) }

// Cache holds replaceable module observations.
func (m Module) Cache() string { return join(m.Dir, "cache", m.Name) }

// Logs contains rotating process diagnostics.
func (m Module) Logs() string { return join(m.Dir, "logs", m.Name) }

// Run contains transient process resources.
func (m Module) Run() string { return join(m.Dir, "run", m.Name) }

// Never turn a failed environment selection into a relative path.
func join(dir string, parts ...string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(append([]string{dir}, parts...)...)
}

// FromArea bridges legacy APIs that take a single store directory. Require
// the full environment shape so standalone stores keep their own layout.
func FromArea(dir, area string) (Environment, bool) {
	base := filepath.Dir(filepath.Clean(dir))
	if filepath.Base(dir) != area || filepath.Base(filepath.Dir(base)) != "environments" {
		return Environment{}, false
	}
	return Environment{Dir: base}, true
}

// LegacyStorage preserves the v2 SDK contract for callers that supply a cache
// directory alone. Managed environments always bind their paths explicitly.
func LegacyStorage(cache string) StoragePaths {
	if cache == "" {
		return StoragePaths{}
	}
	root := filepath.Clean(cache)
	if filepath.Base(root) == "cache" {
		root = filepath.Dir(root)
	}
	return StoragePaths{
		Cache:          cache,
		Snapshots:      filepath.Join(root, "snapshots"),
		Configurations: filepath.Join(cache, "configurations"),
	}
}

// Recovery contains isolated, verified rebuilds. It is never published as latest.
func (m Module) Recovery() string { return m.data("recovery", m.Name) }
