package bootstrap

import "path/filepath"

// Purpose is a public name in the v3 layout and the paths command.
type Purpose string

// Shared and module-specific storage classes.
const (
	Config         Purpose = "config"
	Secrets        Purpose = "secrets"
	Leases         Purpose = "leases"
	Database       Purpose = "database"
	Snapshots      Purpose = "snapshots"
	Artifacts      Purpose = "artifacts"
	Configurations Purpose = "configurations"
	Collections    Purpose = "collections"
	Observations   Purpose = "observations"
	Changes        Purpose = "changes"
	Jobs           Purpose = "jobs"
	Events         Purpose = "events"
	Security       Purpose = "security"
	Recordings     Purpose = "recordings"
	Cache          Purpose = "cache"
	Logs           Purpose = "logs"
	Run            Purpose = "run"
)

// ModuleSpec describes an installed producer. Validate inspects a single
// public document, without opening stores, provider secrets or devices.
type ModuleSpec struct {
	Name     string
	Purposes []Purpose
	Validate func(Env, SettingsFile) error
}

// Location is a managed file or directory. Portable describes the default
// offline transfer set. Authorization and recordings require separate review.
type Location struct {
	Purpose    Purpose `json:"purpose"`
	Module     string  `json:"module"`
	Path       string  `json:"path"`
	Disposable bool    `json:"disposable"`
}

// Portable excludes private, transient and separately managed state.
func (p Purpose) Portable() bool {
	switch p {
	case Config, Database, Snapshots, Configurations, Collections, Observations, Changes, Jobs, Events, Artifacts:
		return true
	case Secrets, Leases, Security, Recordings, Cache, Logs, Run:
		return false
	}
	return false
}

// Locations enumerates the shared roots and the declared module purposes
// without touching the filesystem. Undeclared paths are never inferred.
func (l Layout) Locations(name string, specs []ModuleSpec) ([]Location, error) {
	p, err := l.Environment(name)
	if err != nil {
		return nil, err
	}
	var out []Location
	add := func(purpose Purpose, app, path string) {
		out = append(out, Location{purpose, app, path, purpose == Cache || purpose == Logs || purpose == Run})
	}
	add(Config, "shared", l.ConfigFile())
	add(Config, "shared", filepath.Join(p.Config(), "environment.yml"))
	add(Secrets, "shared", p.Secrets())
	add(Leases, "shared", filepath.Join(l.LeaseRoot(), "leases"))
	add(Database, "shared", p.Database())
	add(Snapshots, "shared", p.SharedSnapshots())
	add(Configurations, "shared", p.SharedConfigurations())
	add(Artifacts, "shared", p.Artifacts())
	add(Cache, "shared", p.SharedCache())
	seen := map[string]bool{}
	for _, spec := range specs {
		m, err := p.Module(spec.Name)
		if err != nil || seen[spec.Name] {
			return nil, FieldError("module")
		}
		seen[spec.Name] = true
		add(Config, m.Name, m.ConfigFile())
		add(Logs, m.Name, m.Logs())
		add(Run, m.Name, m.Run())
		paths := map[Purpose]func() string{
			Cache: m.Cache, Collections: m.Collections, Configurations: m.Configurations, Changes: m.Changes,
			Observations: m.Observations, Events: m.Events, Jobs: m.Jobs, Recordings: m.Recordings, Security: m.Security,
		}
		for _, purpose := range spec.Purposes {
			fn := paths[purpose]
			if fn == nil {
				return nil, FieldError("purpose")
			}
			add(purpose, m.Name, fn())
			delete(paths, purpose)
		}
	}
	return out, nil
}
