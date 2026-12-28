package bootstrap

import (
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/gatework/netops/v2/admission"
)

// CollectionDefaults never governs changes, offline decoders or client pools.
type CollectionDefaults struct {
	Parallel      *int           `yaml:"parallel,omitempty"`
	DeviceTimeout *time.Duration `yaml:"device_timeout,omitempty"`
}

// CollectionSettings adds shared quotas and module defaults for one environment.
type CollectionSettings struct {
	CollectionDefaults `yaml:",inline"`
	MaxParallel        *int                          `yaml:"max_parallel,omitempty"`
	Modules            map[string]CollectionDefaults `yaml:"modules,omitempty"`
}

// Deadlines sets the root SSH defaults without storing any trust or identity data.
type Deadlines struct {
	LoginTimeout   *time.Duration `yaml:"login_timeout,omitempty"`
	CommandTimeout *time.Duration `yaml:"command_timeout,omitempty"`
}

// Freshness controls read-side age thresholds independently of retention.
type Freshness struct {
	Runtime       *time.Duration `yaml:"runtime,omitempty"`
	RunningConfig *time.Duration `yaml:"running_config,omitempty"`
}

type rootKey struct{}
type rootSnapshot struct {
	layout   Layout
	settings RootSettings
}

// WithRootSettings pins the process configuration for the current invocation.
func WithRootSettings(ctx context.Context, l Layout, s RootSettings) context.Context {
	return context.WithValue(ctx, rootKey{}, rootSnapshot{l, s})
}

func (d CollectionDefaults) validate() error {
	if d.Parallel != nil && (*d.Parallel < 1 || *d.Parallel > 500) {
		return FieldError("collect.parallel")
	}
	if d.DeviceTimeout != nil && *d.DeviceTimeout <= 0 {
		return FieldError("collect.device_timeout")
	}
	return nil
}
func (f Freshness) validate() error {
	if f.Runtime != nil && *f.Runtime <= 0 || f.RunningConfig != nil && *f.RunningConfig <= 0 {
		return FieldError("freshness")
	}
	return nil
}
func (r RootSettings) validateDefaults() error {
	if err := r.Collect.validate(); err != nil {
		return err
	}
	if r.SSH.LoginTimeout != nil && *r.SSH.LoginTimeout <= 0 || r.SSH.CommandTimeout != nil && *r.SSH.CommandTimeout <= 0 {
		return FieldError("ssh")
	}
	return r.Freshness.validate()
}
func (e *Environment) applyDefaults(s RootSettings) error {
	if err := e.Collect.validate(); err != nil {
		return err
	}
	if err := e.Freshness.validate(); err != nil {
		return err
	}
	if m := e.Collect.MaxParallel; m != nil && (*m < 1 || *m > 500) {
		return FieldError("collect.max_parallel")
	}
	for name, c := range e.Collect.Modules {
		if !collector(name) || c.validate() != nil || c.DeviceTimeout == nil && c.Parallel == nil {
			return FieldError("collect.modules")
		}
	}
	e.root = s
	e.RuntimeTTL = first(10*time.Minute, e.Freshness.Runtime, s.Freshness.Runtime)
	e.ConfigTTL = first(24*time.Hour, e.Freshness.RunningConfig, s.Freshness.RunningConfig)
	e.SSH.LoginTimeout = cmp.Or(e.SSH.LoginTimeout, first(15*time.Second, s.SSH.LoginTimeout))
	e.SSH.CommandTimeout = cmp.Or(e.SSH.CommandTimeout, first(30*time.Second, s.SSH.CommandTimeout))
	return nil
}
func first[T any](fallback T, choices ...*T) T {
	for _, v := range choices {
		if v != nil {
			return *v
		}
	}
	return fallback
}
func collector(name string) bool {
	switch name {
	case "netops", "swtele", "baseline", "wireless", "fabric", "firemon":
		return true
	}
	return false
}

// ResolvedCollection distinguishes the per-module shared default, this
// invocation's request and the environmental ceiling. No credential fields.
type ResolvedCollection struct { //nolint:recvcheck // JSON maps contain values, while Limit and Observe mutate an invocation.
	JobID          string            `json:"job_id,omitempty"`
	PeakSessions   int               `json:"peak_sessions,omitempty"`
	PeakCommands   int               `json:"peak_commands,omitempty"`
	Commands       int               `json:"commands,omitempty"`
	Module         string            `json:"module"`
	Requested      int               `json:"requested"`
	ModuleParallel int               `json:"module_parallel"`
	MaxParallel    int               `json:"max_parallel"`
	Parallel       int               `json:"effective"`
	Source         string            `json:"source"`
	Limits         []string          `json:"limits"`
	DeviceTimeout  time.Duration     `json:"-"`
	LoginTimeout   time.Duration     `json:"-"`
	CommandTimeout time.Duration     `json:"-"`
	RuntimeTTL     time.Duration     `json:"-"`
	ConfigTTL      time.Duration     `json:"-"`
	Sources        map[string]string `json:"sources"`
}

type collectionFields ResolvedCollection

// CollectionJSON is the exact wire representation of a resolved budget.
// Use this view when deriving schemas for both previews and live receipts.
type CollectionJSON struct {
	collectionFields
	Device        string `json:"device_timeout"`
	Login         string `json:"login_timeout"`
	Command       string `json:"command_timeout"`
	Runtime       string `json:"runtime"`
	RunningConfig string `json:"running_config"`
}

// MarshalJSON emits human-readable durations even for non-addressable values.
func (r ResolvedCollection) MarshalJSON() ([]byte, error) {
	return json.Marshal(CollectionJSON{
		collectionFields: collectionFields(r), Device: r.DeviceTimeout.String(), Login: r.LoginTimeout.String(),
		Command: r.CommandTimeout.String(), Runtime: r.RuntimeTTL.String(), RunningConfig: r.ConfigTTL.String(),
	})
}

// ResolveCollection is a pure operation. Explicit zero denotes an omitted
// option, so flag parsers must reject an explicitly supplied zero.
func (e *Environment) ResolveCollection(module string, explicit int) (ResolvedCollection, error) {
	if !collector(module) {
		return ResolvedCollection{}, FieldError("module")
	}
	if explicit < 0 || explicit > 500 {
		return ResolvedCollection{}, FieldError("parallel")
	}
	if e == nil {
		e = &Environment{}
	}
	s, c := e.root, e.Collect
	m := c.Modules[module]
	r := ResolvedCollection{Module: module, MaxParallel: first(50, c.MaxParallel), Limits: []string{}, Sources: map[string]string{}}
	source := func(k string, root, env, override bool) {
		name := "builtin"
		if root {
			name = "gatework.yml"
		}
		if env {
			name = "environment.yml"
		}
		if override {
			name = "environment.yml:collect.modules." + module
		}
		r.Sources[k] = name
	}
	source("collect.parallel", s.Collect.Parallel != nil, c.Parallel != nil, m.Parallel != nil)
	source("collect.max_parallel", false, c.MaxParallel != nil, false)
	source("collect.device_timeout", s.Collect.DeviceTimeout != nil, c.DeviceTimeout != nil, m.DeviceTimeout != nil)
	source("ssh.login_timeout", s.SSH.LoginTimeout != nil, e.loginSet, false)
	source("ssh.command_timeout", s.SSH.CommandTimeout != nil, e.commandSet, false)
	source("freshness.runtime", s.Freshness.Runtime != nil, e.Freshness.Runtime != nil, false)
	source("freshness.running_config", s.Freshness.RunningConfig != nil, e.Freshness.RunningConfig != nil, false)
	r.ModuleParallel = first(50, m.Parallel, c.Parallel, s.Collect.Parallel)
	r.Requested = cmp.Or(explicit, r.ModuleParallel)
	r.Source = r.Sources["collect.parallel"]
	if explicit > 0 {
		r.Source = "--parallel"
	}
	r.Parallel = r.Requested
	r.Limit(r.MaxParallel, "collect.max_parallel")
	r.DeviceTimeout = first(5*time.Minute, m.DeviceTimeout, c.DeviceTimeout, s.Collect.DeviceTimeout)
	r.LoginTimeout = cmp.Or(e.SSH.LoginTimeout, 15*time.Second)
	r.CommandTimeout = cmp.Or(e.SSH.CommandTimeout, 30*time.Second)
	r.RuntimeTTL = cmp.Or(e.RuntimeTTL, 10*time.Minute)
	r.ConfigTTL = cmp.Or(e.ConfigTTL, 24*time.Hour)
	return r, nil
}

// Limit records only binding constraints. A zero means no additional cap.
func (r *ResolvedCollection) Limit(n int, why string) {
	if n > 0 && n < r.Parallel {
		r.Parallel = n
		r.Limits = append(r.Limits, why)
	}
}

// ReuseAge caps opt-in reuse at the freshness of every required evidence
// class. It never turns an explicit refresh into a cache hit.
func (r ResolvedCollection) ReuseAge(requested time.Duration, runtime, runningConfig bool) time.Duration {
	if runtime && r.RuntimeTTL > 0 {
		requested = min(requested, r.RuntimeTTL)
	}
	if runningConfig && r.ConfigTTL > 0 {
		requested = min(requested, r.ConfigTTL)
	}
	return requested
}

// Observe copies the current job counters without exposing any device fields.
func (r *ResolvedCollection) Observe(ctx context.Context) {
	if r == nil {
		return
	}
	if snap, ok := admission.Current(ctx); ok && snap.Module == r.Module {
		r.JobID = snap.JobID
		r.PeakSessions = snap.Peak
		r.PeakCommands = snap.PeakInFlight
		r.Commands = snap.Commands
	}
}

// BeginCollection is called after validation and dry-run, before device I/O.
// Legacy SDK contexts have no managed directory and keep caller-owned limits.
func BeginCollection(ctx context.Context, e *Environment, module, publication string, parallel int) (context.Context, func(), error) {
	if e == nil || e.Paths.Dir == "" {
		return ctx, func() {}, ctx.Err()
	}
	if parallel <= 0 {
		return ctx, nil, FieldError("parallel")
	}
	r, err := e.ResolveCollection(module, parallel)
	if err != nil {
		return ctx, nil, err
	}
	if err := PrepareFileLimit(ctx, r.Parallel); err != nil {
		return ctx, nil, err
	}
	dir := e.Paths.AdmissionDir()
	if err := CheckManagedPath(e.Paths.Dir, dir); err != nil {
		return ctx, nil, err
	}
	return admission.Begin(ctx, admission.Config{Dir: dir, Module: module, Publication: publication, MaxParallel: r.MaxParallel, ModuleParallel: r.ModuleParallel, Parallel: r.Parallel, DeviceTimeout: r.DeviceTimeout})
}
