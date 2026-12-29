package bootstrap

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"time"

	"github.com/gatework/netops/v2/admission"
)

// Defaults shared by managed configuration, installation and policy resolution.
const (
	DefaultParallel       = 50
	DefaultDeviceTimeout  = 5 * time.Minute
	DefaultLoginTimeout   = 15 * time.Second
	DefaultCommandTimeout = 30 * time.Second
	DefaultFastTTL        = 30 * time.Minute
	DefaultRuntimeTTL     = 2 * time.Hour
	DefaultConfigTTL      = 48 * time.Hour
	DefaultRetryAfter     = 2 * time.Minute
	DefaultConfigVersions = 3
	DefaultFullDays       = 7
	DefaultDailyDays      = 30
)

// Refresh never grants network access. Auto applies only within explicitly
// authorized acquisition scopes. Ordinary reads remain offline.
type Refresh struct {
	Mode       *string        `yaml:"mode,omitempty"`
	RetryAfter *time.Duration `yaml:"retry_after,omitempty"`
}

func (r Refresh) validate() error {
	if r.Mode != nil && *r.Mode != "offline" && *r.Mode != "auto" {
		return FieldError("refresh.mode")
	}
	if r.RetryAfter != nil && *r.RetryAfter <= 0 {
		return FieldError("refresh.retry_after")
	}
	return nil
}

// CollectionDefaults never governs changes, offline decoders or client pools.
type CollectionDefaults struct {
	Schedule      *ModuleSchedule `yaml:"schedule,omitempty"`
	Parallel      *int            `yaml:"parallel,omitempty"`
	DeviceTimeout *time.Duration  `yaml:"device_timeout,omitempty"`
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
	Fast          *time.Duration `yaml:"fast,omitempty"`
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

// ReloadRoot ignores the process snapshot for one fresh configuration read.
// Long-running schedulers recheck authorization before each collection.
func ReloadRoot(ctx context.Context) context.Context {
	return context.WithValue(ctx, rootKey{}, rootSnapshot{})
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
	if f.Fast != nil && *f.Fast <= 0 || f.Runtime != nil && *f.Runtime <= 0 || f.RunningConfig != nil && *f.RunningConfig <= 0 {
		return FieldError("freshness")
	}
	return nil
}
func (r RootSettings) validateDefaults() error {
	if r.Collect.Schedule != nil {
		return FieldError("collect.schedule")
	}
	if err := r.Schedule.validate(); err != nil {
		return err
	}
	if err := r.Collect.validate(); err != nil {
		return err
	}
	if r.SSH.LoginTimeout != nil && *r.SSH.LoginTimeout <= 0 || r.SSH.CommandTimeout != nil && *r.SSH.CommandTimeout <= 0 {
		return FieldError("ssh")
	}
	if err := r.Refresh.validate(); err != nil {
		return err
	}
	return r.Freshness.validate()
}
func (e *Environment) applyDefaults(s RootSettings) error {
	if e.Collect.Schedule != nil {
		return FieldError("collect.schedule")
	}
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
		if c.Schedule != nil {
			if err := c.Schedule.validate(name); err != nil {
				return err
			}
		}
		if !collector(name) || c.validate() != nil || c.DeviceTimeout == nil && c.Parallel == nil && c.Schedule == nil {
			return FieldError("collect.modules")
		}
	}
	if err := e.Refresh.validate(); err != nil {
		return err
	}
	e.root = s
	e.RuntimeTTL = first(DefaultRuntimeTTL, e.Freshness.Runtime, s.Freshness.Runtime)
	e.ConfigTTL = first(DefaultConfigTTL, e.Freshness.RunningConfig, s.Freshness.RunningConfig)
	e.SSH.LoginTimeout = cmp.Or(e.SSH.LoginTimeout, first(DefaultLoginTimeout, s.SSH.LoginTimeout))
	e.SSH.CommandTimeout = cmp.Or(e.SSH.CommandTimeout, first(DefaultCommandTimeout, s.SSH.CommandTimeout))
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
	FastTTL        time.Duration     `json:"-"`
	RetryAfter     time.Duration     `json:"-"`
	RefreshMode    string            `json:"refresh_mode"`
	ConfigVersions int               `json:"config_versions"`
	FullDays       int               `json:"full_days"`
	DailyDays      int               `json:"daily_days"`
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
	Fast          string `json:"fast"`
	Retry         string `json:"retry_after"`
	Runtime       string `json:"runtime"`
	RunningConfig string `json:"running_config"`
}

// MarshalJSON emits human-readable durations even for non-addressable values.
func (r ResolvedCollection) MarshalJSON() ([]byte, error) {
	return json.Marshal(CollectionJSON{
		collectionFields: collectionFields(r), Device: r.DeviceTimeout.String(), Login: r.LoginTimeout.String(),
		Fast: r.FastTTL.String(), Retry: r.RetryAfter.String(), Command: r.CommandTimeout.String(), Runtime: r.RuntimeTTL.String(), RunningConfig: r.ConfigTTL.String(),
	})
}

// UnmarshalJSON is the inverse for archived collection reports. Preserve
// strict decoding even inside a store using DisallowUnknownFields. Older
// reports may omit windows that did not exist when they were recorded.
func (r *ResolvedCollection) UnmarshalJSON(data []byte) error {
	var wire CollectionJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return err
	}
	v := ResolvedCollection(wire.collectionFields)
	for _, field := range []struct {
		value  string
		target *time.Duration
	}{
		{wire.Device, &v.DeviceTimeout}, {wire.Login, &v.LoginTimeout}, {wire.Command, &v.CommandTimeout},
		{wire.Fast, &v.FastTTL}, {wire.Retry, &v.RetryAfter}, {wire.Runtime, &v.RuntimeTTL}, {wire.RunningConfig, &v.ConfigTTL},
	} {
		if field.value == "" {
			continue
		}
		d, err := time.ParseDuration(field.value)
		if err != nil || d < 0 {
			return FieldError("concurrency.duration")
		}
		*field.target = d
	}
	*r = v
	return nil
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
	r := ResolvedCollection{
		Module: module, MaxParallel: first(DefaultParallel, c.MaxParallel),
		ModuleParallel: first(DefaultParallel, m.Parallel, c.Parallel, s.Collect.Parallel),
		Limits:         []string{}, Sources: map[string]string{},
	}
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
	source("freshness.fast", s.Freshness.Fast != nil, e.Freshness.Fast != nil, false)
	source("refresh.mode", s.Refresh.Mode != nil, e.Refresh.Mode != nil, false)
	source("refresh.retry_after", s.Refresh.RetryAfter != nil, e.Refresh.RetryAfter != nil, false)
	source("history.config_versions", false, e.History.ConfigVersions != nil, false)
	source("history.full_days", false, e.History.FullDays != nil, false)
	source("history.daily_days", false, e.History.DailyDays != nil, false)
	source("freshness.runtime", s.Freshness.Runtime != nil, e.Freshness.Runtime != nil, false)
	source("freshness.running_config", s.Freshness.RunningConfig != nil, e.Freshness.RunningConfig != nil, false)
	if err := e.applyLegacySources(&r); err != nil {
		return ResolvedCollection{}, err
	}
	r.Requested = cmp.Or(explicit, r.ModuleParallel)
	r.Source = r.Sources["collect.parallel"]
	if explicit > 0 {
		r.Source = "--parallel"
	}
	r.Parallel = r.Requested
	r.Limit(r.MaxParallel, "collect.max_parallel")
	r.DeviceTimeout = first(DefaultDeviceTimeout, m.DeviceTimeout, c.DeviceTimeout, s.Collect.DeviceTimeout)
	r.LoginTimeout = cmp.Or(e.SSH.LoginTimeout, DefaultLoginTimeout)
	r.CommandTimeout = cmp.Or(e.SSH.CommandTimeout, DefaultCommandTimeout)
	r.RuntimeTTL = cmp.Or(e.RuntimeTTL, DefaultRuntimeTTL)
	r.FastTTL, r.RetryAfter, r.RefreshMode = e.FastAge(), e.RetryWindow(), e.refreshMode()
	r.ConfigVersions = e.History.Versions()
	var err error
	if r.FullDays, r.DailyDays, err = e.History.Days(); err != nil {
		return ResolvedCollection{}, err
	}
	r.ConfigTTL = cmp.Or(e.ConfigTTL, DefaultConfigTTL)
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

type refreshGuardKey struct{}

// WithScheduledRefresh requests retry protection even for fresh samples.
// The check runs under the publication lock before opening a session.
func WithScheduledRefresh(ctx context.Context, check func(context.Context) error) context.Context {
	if check == nil {
		return ctx
	}
	previous, _ := ctx.Value(refreshGuardKey{}).(func(context.Context) error)
	if previous != nil {
		current := check
		check = func(c context.Context) error {
			if err := previous(c); err != nil {
				return err
			}
			return current(c)
		}
	}
	return context.WithValue(admission.Scheduled(ctx), refreshGuardKey{}, check)
}

// IsScheduledRefresh reports whether collection needs a publication guard.
func IsScheduledRefresh(ctx context.Context) bool { return ctx.Value(refreshGuardKey{}) != nil }

// BeginRefresh installs retry state after the publication lock and before
// opening any session. Only explicitly selected collection commands use it.
func BeginRefresh(ctx context.Context, e *Environment, module string, parallel int, automatic bool) (context.Context, func(), error) {
	limited, finish, err := BeginCollection(ctx, e, module, module, parallel)
	if err != nil || e == nil || e.Paths.Dir == "" {
		return limited, finish, err
	}
	if check, ok := ctx.Value(refreshGuardKey{}).(func(context.Context) error); ok {
		if err := check(limited); err != nil {
			finish()
			return ctx, nil, err
		}
		automatic = true
	}
	next, flush, err := admission.Refresh(limited, e.RetryWindow(), automatic)
	if err != nil {
		finish()
		return ctx, nil, err
	}
	return next, func() { defer finish(); flush() }, nil
}

func (e Environment) refreshMode() string {
	return first("offline", e.Refresh.Mode, e.root.Refresh.Mode)
}

// AutomaticAge is consulted only by foreground collect when the caller
// omitted --max-age. Explicit zero always means a fresh acquisition.
func (e *Environment) AutomaticAge(runtime, configuration bool) time.Duration {
	if e == nil || e.Paths.Dir == "" || e.refreshMode() != "auto" {
		return 0
	}
	r := ResolvedCollection{RuntimeTTL: cmp.Or(e.RuntimeTTL, DefaultRuntimeTTL), ConfigTTL: cmp.Or(e.ConfigTTL, DefaultConfigTTL)}
	return r.ReuseAge(max(r.RuntimeTTL, r.ConfigTTL), runtime, configuration)
}

// FastAge is capped by any tighter runtime requirement.
func (e Environment) FastAge() time.Duration {
	return min(cmp.Or(e.RuntimeTTL, DefaultRuntimeTTL), first(DefaultFastTTL, e.Freshness.Fast, e.root.Freshness.Fast))
}

// RetryWindow protects unreachable targets against repeated auto refresh.
func (e Environment) RetryWindow() time.Duration {
	return first(DefaultRetryAfter, e.Refresh.RetryAfter, e.root.Refresh.RetryAfter)
}
