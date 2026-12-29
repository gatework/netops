package bootstrap

import (
	"context"
	"path/filepath"
	"time"

	"go.yaml.in/yaml/v3"
)

// Early layout-4 projects kept per-module parallelism and two environment
// TTLs in flat fields. Translate only declared values, never decoder defaults.
// No input file is changed; the effective report names the actual source.
type legacySettings struct {
	runtime, config bool
	module          string
	parallel        int
}

func (e *Environment) legacyFreshness(raw map[string]yaml.Node) error {
	for _, field := range []struct {
		name  string
		value **time.Duration
		used  *bool
	}{
		{"runtime_ttl", &e.Freshness.Runtime, &e.legacy.runtime},
		{"config_ttl", &e.Freshness.RunningConfig, &e.legacy.config},
	} {
		node, ok := raw[field.name]
		if !ok {
			continue
		}
		var d time.Duration
		if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" || node.Decode(&d) != nil || d <= 0 {
			return FieldError(field.name)
		}
		if *field.value == nil {
			*field.value = &d
			*field.used = true
		}
	}
	return nil
}

// ModuleParallel reads the legacy concurrency setting from the selected
// module document without resolving inventory, credentials or other files.
func ModuleParallel(body []byte) (int, error) {
	var fields map[string]yaml.Node
	if yaml.Unmarshal(body, &fields) != nil {
		return 0, ErrConfig
	}
	return legacyParallel(fields)
}

func legacyParallel(fields map[string]yaml.Node) (int, error) {
	node, ok := fields["parallel"]
	if !ok {
		return 0, nil
	}
	var n int
	if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!int" || node.Decode(&n) != nil || n < 1 || n > MaxActiveDevices {
		return 0, FieldError("parallel")
	}
	return n, nil
}

// WithModuleParallel binds an old module setting to this invocation only.
// Disabled or missing settings have no effect. Shared profiles stay immutable.
func (e *Environment) WithModuleParallel(module string, n int) *Environment {
	if e == nil || n == 0 || e.Paths.Dir == "" {
		return e
	}
	profile := *e
	profile.legacy.module, profile.legacy.parallel = module, n
	return &profile
}

func (e *Environment) applyLegacySources(r *ResolvedCollection) error {
	module := r.Module
	if e.legacy.runtime {
		r.Sources["freshness.runtime"] = "environment.yml:runtime_ttl"
	}
	if e.legacy.config {
		r.Sources["freshness.running_config"] = "environment.yml:config_ttl"
	}
	if e.legacy.module == module && e.legacy.parallel != 0 && r.Sources["collect.parallel"] == "builtin" {
		if e.legacy.parallel < 1 || e.legacy.parallel > MaxActiveDevices {
			return FieldError("parallel")
		}
		r.ModuleParallel = e.legacy.parallel
		r.Sources["collect.parallel"] = module + ".yml:parallel"
	}
	return nil
}

// ExplainCollection reads only the named module's optional public settings.
// Execution uses its already selected document, including any --settings override.
func (e *Environment) ExplainCollection(ctx context.Context, module string, explicit int, disabled bool) (ResolvedCollection, error) {
	if !collector(module) || disabled || e == nil || e.Paths.Dir == "" {
		return e.ResolveCollection(module, explicit)
	}
	path := filepath.Join(e.Paths.Config(), module+".yml")
	if err := CheckManagedPath(e.Paths.Dir, path); err != nil {
		return ResolvedCollection{}, err
	}
	body, _, err := ReadFile(ctx, path, true)
	if err != nil {
		return ResolvedCollection{}, err
	}
	n, err := ModuleParallel(body)
	if err != nil {
		return ResolvedCollection{}, err
	}
	return e.WithModuleParallel(module, n).ResolveCollection(module, explicit)
}
