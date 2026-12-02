package bootstrap

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"time"
)

// Environment describes the common sources and connection settings for one network.
type Environment struct {
	Name string `yaml:"-"`
	// NameSource and Path identify the selection and the profile that was read.
	NameSource string        `yaml:"-" json:"-"`
	Path       string        `yaml:"-" json:"-"`
	CacheDir   string        `yaml:"-"`
	Inventory  string        `yaml:"inventory"`
	EnvFile    string        `yaml:"env_file"`
	SSH        SSHSettings   `yaml:"ssh"`
	ConfigTTL  time.Duration `yaml:"config_ttl"`
	// RuntimeTTL controls reuse of runtime observations. Unset inherits ConfigTTL.
	RuntimeTTL time.Duration `yaml:"runtime_ttl"`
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

var environmentName = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")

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

// ReadEnvironment resolves a named network without opening its cache or credentials.
// A nil result means there is no configured default environment.
func (e Env) ReadEnvironment(ctx context.Context, explicit, configured string) (*Environment, error) {
	name, source := e.selectEnvironment(explicit, configured)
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
	dataDir := e.EnvironmentDir(name)
	if dataDir == "" {
		return nil, fmt.Errorf("%w: environment requires a data directory", ErrConfig)
	}
	profile := Environment{Name: name, NameSource: source, Path: path, CacheDir: filepath.Join(dataDir, "cache"), ConfigTTL: 24 * time.Hour}
	if err := DecodeYAML(body, &profile); err != nil {
		// A YAML decoder error can include the rejected value from an SSH field.
		return nil, fmt.Errorf("%w: invalid environment settings in %s", ErrConfig, path)
	}
	profile.RuntimeTTL = cmp.Or(profile.RuntimeTTL, profile.ConfigTTL)
	if profile.RuntimeTTL < 0 || profile.ConfigTTL <= 0 || profile.SSH.Port < 0 || profile.SSH.Port > 65535 || profile.SSH.ConnectRetries < 0 || profile.SSH.LoginTimeout < 0 || profile.SSH.CommandTimeout < 0 {
		return nil, fmt.Errorf("%w: invalid TTL, port, retry count or timeout in %s", ErrConfig, path)
	}
	profile.Inventory = ResolvePath(profile.Inventory, dir, e.Home)
	profile.EnvFile = ResolvePath(profile.EnvFile, dir, e.Home)
	profile.SSH.KnownHosts = ResolvePath(profile.SSH.KnownHosts, dir, e.Home)
	return &profile, nil
}
