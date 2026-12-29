package bootstrap

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"
)

// Environment describes the common sources and connection settings for one network.
type Environment struct { //nolint:recvcheck // Value accessors support temporary profiles. Resolution also accepts a nil optional profile.
	Refresh              Refresh            `yaml:"refresh,omitempty" json:"-"`
	Collect              CollectionSettings `yaml:"collect,omitempty" json:"-"`
	Freshness            Freshness          `yaml:"freshness,omitempty" json:"-"`
	root                 RootSettings
	legacy               legacySettings
	loginSet, commandSet bool
	Name                 string `yaml:"-"`
	// ExecutionOwner is the environment's explicit device-write authority.
	ExecutionOwner string `yaml:"execution_owner,omitempty" json:"execution_owner,omitempty"`
	// NameSource and Path identify the selection and the profile that was read.
	NameSource string           `yaml:"-" json:"-"`
	Path       string           `yaml:"-" json:"-"`
	CacheDir   string           `yaml:"-"`
	Paths      EnvironmentPaths `yaml:"-" json:"-"`
	Inventory  string           `yaml:"inventory"`
	EnvFile    string           `yaml:"env_file"`
	SSH        SSHSettings      `yaml:"ssh"`
	ConfigTTL  time.Duration    `yaml:"config_ttl"`
	// RuntimeTTL controls reuse of runtime observations. Unset inherits ConfigTTL.
	RuntimeTTL          time.Duration   `yaml:"runtime_ttl"`
	History             HistorySettings `yaml:"history,omitempty" json:"history,omitzero"`
	knownHostsDefaulted bool
}

// KnownHostsDefaulted distinguishes the managed fallback from explicit trust
// when an application applies policy overrides after loading the profile.
func (e Environment) KnownHostsDefaulted() bool { return e.knownHostsDefaulted }

// OwnerFor resolves the sole execution owner. A disagreement is never
// resolved by precedence. Missing or invalid declarations are read-only.
func (e Environment) OwnerFor(deviceOwner string) string {
	if e.ExecutionOwner != "" && deviceOwner != "" && e.ExecutionOwner != deviceOwner {
		return ""
	}
	switch owner := cmp.Or(deviceOwner, e.ExecutionOwner); owner {
	case "cli", "motor":
		return owner
	default:
		return ""
	}
}

// SSHSettings controls the transport and device command deadlines.
type SSHSettings struct {
	KnownHosts     string        `yaml:"known_hosts"`
	HostKeyPolicy  string        `yaml:"host_key_policy"`
	Jump           string        `yaml:"jump_host"`
	Port           int           `yaml:"port"`
	LoginTimeout   time.Duration `yaml:"login_timeout"`
	CommandTimeout time.Duration `yaml:"command_timeout"`
	ConnectRetries int           `yaml:"connect_retries"`
	Legacy         bool          `yaml:"legacy"`
}

// EnvironmentNamePattern is the shared grammar for 1–64 character environment names.
const EnvironmentNamePattern = "^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$"

var environmentName = regexp.MustCompile(EnvironmentNamePattern)

func (e Env) selectEnvironment(explicit, configured string) (name, source string) {
	switch {
	case explicit != "":
		return explicit, "flag"
	case e.Environ["GATEWORK_ENVIRONMENT"] != "":
		return e.Environ["GATEWORK_ENVIRONMENT"], "GATEWORK_ENVIRONMENT"
	case configured != "":
		return configured, "settings"
	default:
		return "default", "default"
	}
}

// SuiteProfile resolves the selected environment from the shared configuration.
func (e Env) SuiteProfile(ctx context.Context, explicit, configured string) (string, string, *Environment, error) {
	if e.Managed() {
		return e.managedProfile(ctx, explicit, configured)
	}
	return e.readSuite(ctx, explicit, configured, SettingsFile{})
}

// Resolve a linked suite relative to its resolved document, consistently with
// ReadSettings. If the invocation has already selected it, use that snapshot.
func (e Env) readSuite(ctx context.Context, explicit, configured string, doc SettingsFile) (string, string, *Environment, error) {
	if err := ctx.Err(); err != nil {
		return "", "", nil, err
	}
	dir := e.ConfigDir()
	if dir == "" {
		return e.suiteProfile(explicit, configured, SettingsFile{})
	}
	path := filepath.Join(dir, "netops.yml")
	if doc.Path == path || (doc.Source == "home" && e.App == "netops" && doc.Path != "") {
		return e.suiteProfile(explicit, configured, doc)
	}
	resolved, err := documentPath(path)
	if errors.Is(err, fs.ErrNotExist) {
		return e.suiteProfile(explicit, configured, SettingsFile{})
	}
	if err != nil {
		return "", "", nil, err
	}
	if resolved == doc.Path {
		return e.suiteProfile(explicit, configured, doc)
	}
	body, _, err := ReadFile(ctx, resolved, false)
	if err != nil {
		return "", "", nil, err
	}
	return e.suiteProfile(explicit, configured, SettingsFile{Path: resolved, Body: body})
}

func (e Env) suiteProfile(explicit, configured string, doc SettingsFile) (string, string, *Environment, error) {
	var conf struct {
		Default string `yaml:"environment"`
		// netops.yml also contains the standalone CLI profile. Only that
		// application interprets these fields.
		Snapshot     yaml.Node            `yaml:"snapshot"`
		Inventory    yaml.Node            `yaml:"inventory"`
		Netdisco     yaml.Node            `yaml:"netdisco"`
		Directory    yaml.Node            `yaml:"directory"`
		Parallel     yaml.Node            `yaml:"parallel"`
		Timeout      yaml.Node            `yaml:"timeout"`
		SSH          yaml.Node            `yaml:"ssh"`
		TFTP         yaml.Node            `yaml:"tftp"`
		Environments map[string]yaml.Node `yaml:"environments"`
	}
	if err := DecodeYAML(doc.Body, &conf); err != nil {
		return "", "", nil, fmt.Errorf("%w: invalid netops.yml", ErrConfig)
	}
	name, source := e.selectEnvironment(explicit, cmp.Or(configured, conf.Default))
	if !environmentName.MatchString(name) {
		return "", "", nil, fmt.Errorf("%w: invalid environment", ErrConfig)
	}
	node, ok := conf.Environments[name]
	if !ok {
		return name, source, nil, nil
	}
	selected, err := yaml.Marshal(node)
	if err != nil {
		return "", "", nil, err
	}
	p, err := e.decodeEnvironment(selected, name, source, doc.Path)
	return name, source, p, err
}

// DeclaredEnvironments validates profiles in one local document without
// consulting active deployment settings or resolving credentials. The caller
// first validates the outer document against its application schema.
func (e Env) DeclaredEnvironments(ctx context.Context, doc SettingsFile) ([]Environment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var conf struct {
		Default      string               `yaml:"environment"`
		Environments map[string]yaml.Node `yaml:"environments"`
	}
	if yaml.Unmarshal(doc.Body, &conf) != nil {
		return nil, ErrConfig
	}
	if _, ok := conf.Environments[conf.Default]; conf.Default != "" && !ok {
		return nil, FieldError("environment")
	}
	profiles := make([]Environment, 0, len(conf.Environments))
	for _, name := range slices.Sorted(maps.Keys(conf.Environments)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !environmentName.MatchString(name) {
			return nil, FieldError("environment")
		}
		body, err := yaml.Marshal(conf.Environments[name])
		if err != nil {
			return nil, ErrConfig
		}
		profile, err := e.decodeEnvironment(body, name, "declaration", doc.Path)
		if err != nil {
			return nil, fmt.Errorf("%w: environment %s: %w", ErrConfig, name, err)
		}
		profiles = append(profiles, *profile)
	}
	return profiles, nil
}

// ReadEnvironment resolves a named network without opening its cache or credentials.
// A nil result means there is no configured default environment.
func (e Env) ReadEnvironment(ctx context.Context, explicit, configured string) (*Environment, error) {
	return e.ReadEnvironmentFrom(ctx, explicit, configured, SettingsFile{})
}

// ReadEnvironmentFrom reuses the already selected netops.yml when it is the
// shared suite file. Local tool settings cannot replace a deployment profile.
func (e Env) ReadEnvironmentFrom(ctx context.Context, explicit, configured string, doc SettingsFile) (*Environment, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.Managed() {
		_, _, p, err := e.managedProfile(ctx, explicit, configured)
		return p, err
	}
	name, source, suite, err := e.readSuite(ctx, explicit, configured, doc)
	if err != nil || suite != nil {
		return suite, err
	}
	if !environmentName.MatchString(name) {
		return nil, fmt.Errorf("%w: invalid environment name %q", ErrConfig, name)
	}
	configDir := e.ConfigDir()
	if configDir == "" {
		if source == "default" {
			return nil, nil //nolint:nilnil // An absent optional default leaves the tool in standalone mode.
		}
		return nil, fmt.Errorf("%w: environment requires a configuration directory", ErrConfig)
	}
	dir := filepath.Join(configDir, "environments")
	path := filepath.Join(dir, name+".yml")
	body, found, err := ReadFile(ctx, path, source == "default")
	if err != nil {
		return nil, fmt.Errorf("%w: environment %s: %w", ErrConfig, name, err)
	}
	if !found {
		return nil, nil //nolint:nilnil // An absent optional default leaves the tool in standalone mode.
	}
	return e.decodeEnvironment(body, name, source, path)
}

func (e Env) decodeEnvironment(body []byte, name, source, path string) (*Environment, error) {
	dir := filepath.Dir(path)
	profile, err := e.StorageProfile(name)
	if err != nil {
		return nil, err
	}
	profile.NameSource, profile.Path, profile.ConfigTTL = source, path, 24*time.Hour
	if err := DecodeYAML(body, &profile); err != nil {
		// A YAML decoder error can include the rejected value from an SSH field.
		return nil, fmt.Errorf("%w: invalid environment settings in %s", ErrConfig, path)
	}
	if _, _, err := profile.History.Days(); err != nil {
		return nil, err
	}
	profile.RuntimeTTL = cmp.Or(profile.RuntimeTTL, profile.ConfigTTL)
	if err := profile.SSH.Validate(); err != nil {
		return nil, err
	}
	if profile.RuntimeTTL < 0 || profile.ConfigTTL <= 0 {
		return nil, fmt.Errorf("%w: invalid TTL, port, retry count or timeout in %s", ErrConfig, path)
	}
	profile.Inventory = ResolvePath(profile.Inventory, dir, e.Home)
	profile.EnvFile = ResolvePath(profile.EnvFile, dir, e.Home)
	profile.SSH.KnownHosts = ResolvePath(profile.SSH.KnownHosts, dir, e.Home)
	if e.Managed() {
		p := profile.Paths
		if err = e.checkUnder(p.Config(), profile.Inventory); err != nil {
			return nil, err
		}
		profile.knownHostsDefaulted = profile.SSH.KnownHosts == ""
		profile.SSH.KnownHosts, err = e.knownHosts(p.Config(), profile.SSH.KnownHosts)
		if err != nil {
			return nil, err
		}
		if err = e.checkUnder(p.Secrets(), profile.EnvFile); err != nil {
			return nil, FieldError("env_file")
		}
	}
	return &profile, nil
}

// EnvironmentName returns the selected namespace, including standalone mode.
func (e Env) EnvironmentName(profile *Environment) string {
	if profile != nil && profile.Name != "" {
		return profile.Name
	}
	return cmp.Or(e.Environ["GATEWORK_ENVIRONMENT"], "default")
}

// Validate enforces the transport's policy and retry limits before any I/O.
func (s SSHSettings) Validate() error {
	if s.LoginTimeout < 0 || s.CommandTimeout < 0 || s.ConnectRetries < 0 || s.ConnectRetries > 5 || s.Port < 0 || s.Port > 65535 {
		return fmt.Errorf("%w: invalid ssh port, retry count or timeout", ErrConfig)
	}
	switch s.HostKeyPolicy {
	case "", "strict", "accept-new":
		return nil
	case "replace":
		if s.KnownHosts != "" {
			return nil
		}
	case "accept_new":
		return fmt.Errorf("%w: use accept-new instead of accept_new", ErrConfig)
	}
	return fmt.Errorf("%w: invalid ssh host key settings", ErrConfig)
}
