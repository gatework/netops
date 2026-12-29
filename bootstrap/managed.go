package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// RootSettings is the complete schema of gatework.yml.
type RootSettings struct {
	Schedule           ScheduleSettings   `yaml:"schedule,omitempty"`
	Refresh            Refresh            `yaml:"refresh,omitempty"`
	Collect            CollectionDefaults `yaml:"collect,omitempty"`
	SSH                Deadlines          `yaml:"ssh,omitempty"`
	Freshness          Freshness          `yaml:"freshness,omitempty"`
	Version            int                `yaml:"layout_version"`
	DefaultEnvironment string             `yaml:"default_environment,omitempty"`
	Logging            Logging            `yaml:"logging,omitempty"`
}

// Logging configures diagnostics independently from event and audit retention.
type Logging struct {
	Level string `yaml:"level,omitempty"`
	File  struct {
		Enabled bool `yaml:"enabled"`
		Size    int  `yaml:"max_size_mb"`
		Age     int  `yaml:"max_age_days"`
		Backups int  `yaml:"max_backups"`
	} `yaml:"file,omitempty"`
}

func (l Layout) Read(ctx context.Context) (RootSettings, error) {
	if snapshot, ok := ctx.Value(rootKey{}).(rootSnapshot); ok && snapshot.layout == l {
		return snapshot.settings, ctx.Err()
	}
	var s RootSettings
	s.Logging.File.Size, s.Logging.File.Age, s.Logging.File.Backups = 50, 14, 10
	if err := CheckManagedPath(l.root, l.ConfigFile()); err != nil {
		return s, err
	}
	info, err := os.Stat(l.root)
	if err != nil {
		return s, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return s, fmt.Errorf("%w: %w，必须是私有目录 (0700)", ErrConfig, FieldError("GATEWORK_HOME"))
	}
	body, _, err := ReadFile(ctx, l.ConfigFile(), false)
	if err != nil {
		return s, err
	}
	if DecodeYAML(body, &s) != nil || policyScalars(body) != nil {
		return s, fmt.Errorf("%w: %w", ErrConfig, FieldError("gatework.yml"))
	}
	if s.Version != LayoutVersion {
		return s, fmt.Errorf("%w: %w，需要布局版本 %d", ErrConfig, FieldError("layout_version"), LayoutVersion)
	}
	if err := s.validateDefaults(); err != nil {
		return s, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	if s.DefaultEnvironment != "" && !environmentName.MatchString(s.DefaultEnvironment) {
		return s, fmt.Errorf("%w: %w", ErrConfig, FieldError("default_environment"))
	}
	f := s.Logging.File
	if f.Size < 1 || f.Size > 10240 || f.Age < 1 || f.Age > 36500 || f.Backups < 1 || f.Backups > 10000 {
		return s, FieldError("logging.file")
	}
	if _, err := OperationLogger(os.Stderr, s.Logging.Level); err != nil {
		return s, fmt.Errorf("%w: %w", ErrConfig, FieldError("logging.level"))
	}
	return s, nil
}

// Environments lists registered namespaces without creating or opening stores.
func (l Layout) Environments() ([]string, error) {
	base := filepath.Join(l.root, "environments")
	if err := CheckManagedPath(l.root, base); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	seen := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !environmentName.MatchString(name) || seen[strings.ToLower(name)] {
			return nil, FieldError("environments")
		}
		seen[strings.ToLower(name)] = true
		names = append(names, name)
	}
	return names, nil
}

// checkPathType also allows a missing leaf, so diagnostics never create paths.
// Ancestors must first be checked with CheckManagedPath.
func checkPathType(path string, directory bool) error {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if directory && !st.IsDir() || !directory && !st.Mode().IsRegular() {
		return fmt.Errorf("%w: unexpected managed path type", ErrConfig)
	}
	return nil
}

func (l Layout) checkPaths(directory bool, paths ...string) error {
	for _, path := range paths {
		if err := CheckManagedPath(l.root, path); err != nil {
			return err
		}
		if err := checkPathType(path, directory); err != nil {
			return err
		}
	}
	return nil
}

// CheckEnvironment guards the shared storage boundaries before credential
// resolution or store creation. Never recurse through files or user artifacts.
func (l Layout) CheckEnvironment(name string) error {
	p, err := l.Environment(name)
	if err != nil {
		return err
	}
	names, err := l.Environments()
	if err != nil {
		return err
	}
	for _, other := range names {
		if other != name && strings.EqualFold(name, other) {
			return FieldError("environment")
		}
	}
	if err := l.checkPaths(true, p.AdmissionDir(), l.LeaseRoot(), filepath.Join(l.LeaseRoot(), "leases"), p.Config(),
		p.Secrets(), p.Artifacts(), p.SharedCache(), p.SharedConfigurations(), p.SharedSnapshots()); err != nil {
		return err
	}
	return l.checkPaths(false, p.Database(), filepath.Join(p.Config(), "environment.yml"), p.KnownHosts())
}

// CheckModule checks all standard roots, including the final directories.
func (l Layout) CheckModule(name, app string) error {
	p, err := l.Environment(name)
	if err != nil {
		return err
	}
	m, err := p.Module(app)
	if err != nil {
		return err
	}
	if err := l.checkPaths(true, m.Batches(), m.Changes(), filepath.Join(m.Changes(), "plans"),
		filepath.Join(m.Changes(), "attempts"), m.Observations(), m.Configurations(), m.Recordings(),
		m.Security(), m.Jobs(), m.Events(), m.Cache(), m.Run(), filepath.Join(m.Run(), "tmp")); err != nil {
		return err
	}
	if err := l.checkPaths(false, m.ConfigFile(), filepath.Join(m.Changes(), "journal.sqlite")); err != nil {
		return err
	}
	return l.checkPublished(m)
}

// checkPublished accepts only relative links into this producer's batches.
// Incremental collectors publish independent views inside latest/.
func (l Layout) checkPublished(m ModulePaths) error {
	dir := filepath.Join(m.Collections(), "latest")
	st, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return l.checkLink(dir, m.Batches())
	}
	for _, view := range []string{"backup", "commands"} {
		if err = l.checkLink(filepath.Join(dir, view), m.Batches()); err != nil {
			return err
		}
	}
	return nil
}
func (l Layout) checkLink(link, batches string) error {
	st, err := os.Lstat(link)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	rel, err := os.Readlink(link)
	if err != nil || filepath.IsAbs(rel) {
		return FieldError("latest")
	}
	target := filepath.Join(filepath.Dir(link), rel)
	if filepath.Dir(target) != batches {
		return FieldError("latest")
	}
	if err = CheckManagedPath(l.root, target); err != nil {
		return err
	}
	expected, err := filepath.Rel(filepath.Dir(link), target)
	if err != nil || rel != expected {
		return FieldError("latest")
	}
	return nil
}

func (e Env) managedProfile(ctx context.Context, explicit, configured string) (string, string, *Environment, error) {
	if configured != "" && configured != e.EnvironmentName(nil) && configured != explicit {
		return "", "", nil, FieldError("environment")
	}
	name, source := e.selectEnvironment(explicit, "")
	if explicit != "" && e.Environ["GATEWORK_ENVIRONMENT"] != "" && explicit != e.Environ["GATEWORK_ENVIRONMENT"] {
		return "", "", nil, FieldError("environment")
	}
	l, err := ResolveLayout(e)
	if err != nil {
		return "", "", nil, err
	}
	if err = l.CheckEnvironment(name); err != nil {
		return "", "", nil, err
	}
	if e.App != "" {
		if err = l.CheckModule(name, e.App); err != nil {
			return "", "", nil, err
		}
	}
	p, _ := l.Environment(name)
	file := filepath.Join(p.Config(), "environment.yml")
	if err = CheckManagedPath(l.root, file); err != nil {
		return "", "", nil, err
	}
	body, ok, err := readEnvironmentDocument(ctx, file, source == "default")
	if errors.Is(err, fs.ErrNotExist) {
		return name, source, nil, missingSettings("environment", name)
	}
	if err != nil {
		return name, source, nil, fmt.Errorf("%w: environment %s: %w", ErrConfig, name, err)
	}
	if !ok {
		return name, source, nil, nil
	}
	root, err := l.Read(ctx)
	if err != nil {
		return name, source, nil, err
	}
	var raw map[string]yaml.Node
	if yaml.Unmarshal(body, &raw) != nil || policyScalars(body) != nil {
		return name, source, nil, ErrConfig
	}
	for _, key := range []string{"parallel", "timeout"} {
		if _, ok := raw[key]; ok {
			return name, source, nil, FieldError(key)
		}
	}
	profile, err := e.decodeEnvironment(body, name, source, file)
	if err != nil {
		return name, source, nil, err
	}
	if err := profile.legacyFreshness(raw); err != nil {
		return name, source, nil, err
	}
	if err := profile.checkDeclaredSSH(raw); err != nil {
		return name, source, nil, err
	}
	if err = profile.applyDefaults(root); err != nil {
		return name, source, nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	if snapshot, ok := ctx.Value(environmentSnapshotKey{}).(environmentSnapshot); ok && snapshot.file == file && profile.Inventory == filepath.Join(p.Config(), "inventory.yml") {
		if err = profile.CheckInventory(); err != nil {
			return name, source, nil, err
		}
	}
	return name, source, profile, nil
}

func (e *Environment) checkDeclaredSSH(raw map[string]yaml.Node) error {
	e.loginSet = e.SSH.LoginTimeout != 0
	e.commandSet = e.SSH.CommandTimeout != 0
	if ssh, ok := raw["ssh"]; ok {
		var fields map[string]yaml.Node
		if ssh.Decode(&fields) != nil {
			return FieldError("ssh")
		}
		if _, ok = fields["login_timeout"]; ok && !e.loginSet {
			return FieldError("ssh.login_timeout")
		}
		if _, ok = fields["command_timeout"]; ok && !e.commandSet {
			return FieldError("ssh.command_timeout")
		}
	}

	return nil
}

// CheckInventory suggests initialization only if it can restore the declared file.
func (e Environment) CheckInventory() error {
	if e.Inventory == "" {
		return nil
	}
	info, err := os.Lstat(e.Inventory)
	if errors.Is(err, fs.ErrNotExist) && e.Inventory == filepath.Join(e.Paths.Config(), "inventory.yml") {
		return missingSettings("inventory", e.Name)
	}
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %w，请检查清单路径和权限", ErrConfig, FieldError("inventory"))
	}
	return nil
}

// RequireEnvironment ensures the configured default has a managed profile.
func (l Layout) RequireEnvironment(name string) error {
	if err := l.CheckEnvironment(name); err != nil {
		return err
	}
	p, _ := l.Environment(name)
	_, err := os.Lstat(filepath.Join(p.Config(), "environment.yml"))
	if errors.Is(err, fs.ErrNotExist) {
		return missingSettings("environment", name)
	}
	return err
}

func readEnvironmentDocument(ctx context.Context, file string, optional bool) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	snapshot, ok := ctx.Value(environmentSnapshotKey{}).(environmentSnapshot)
	if ok && snapshot.file == file {
		return snapshot.body, true, nil
	}
	return ReadFile(ctx, file, optional)
}

// CheckModuleSettings prevents module documents from selecting another
// environment. A caller must bind the environment before reading the module.
func CheckModuleSettings(body []byte) error {
	var refs map[string]yaml.Node
	if err := yaml.Unmarshal(body, &refs); err != nil {
		return ErrConfig
	}
	if _, err := legacyParallel(refs); err != nil {
		return err
	}
	for _, k := range []string{"environment", "environments", "workers", "timeout", "ssh", "collect", "freshness", "config_ttl", "runtime_ttl", "device_timeout", "max_parallel"} {
		if _, ok := refs[k]; ok {
			return FieldError(k)
		}
	}
	return nil
}

// Reject nulls and implicit float-to-int conversions in quota fields.
// KnownFields still validates the complete schema and rejects duplicate keys.
func policyScalars(body []byte) error {
	var raw map[string]yaml.Node
	if err := yaml.Unmarshal(body, &raw); err != nil {
		return ErrConfig
	}
	for _, section := range []string{"collect", "freshness", "ssh", "refresh", "history", "schedule"} {
		node, ok := raw[section]
		if !ok {
			continue
		}
		if node.Kind != yaml.MappingNode {
			return FieldError(section)
		}
		if err := checkPolicyNode(&node, section); err != nil {
			return err
		}
	}
	return nil
}

func checkPolicyNode(n *yaml.Node, section string) error {
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		if v.Kind == yaml.AliasNode || k == "<<" {
			return FieldError(section)
		}
		if v.Kind == yaml.MappingNode {
			if err := checkPolicyNode(v, section); err != nil {
				return err
			}
			continue
		}
		switch k {
		case "parallel", "max_parallel", "full_days", "daily_days", "config_versions":
			if v.ShortTag() != "!!int" {
				return FieldError(section)
			}
		case "enabled", "all":
			if v.ShortTag() != "!!bool" {
				return FieldError(section)
			}
		case "select":
			if !stringSequence(v) {
				return FieldError(section)
			}
		case "offset", "timeout", "device_timeout", "command_timeout", "login_timeout", "runtime", "running_config", "fast", "mode", "retry_after":
			if v.ShortTag() != "!!str" {
				return FieldError(section)
			}
		default:
			if section == "collect" && v.ShortTag() == "!!null" {
				return FieldError(section)
			}
		}
	}
	return nil
}

func stringSequence(v *yaml.Node) bool {
	if v.Kind != yaml.SequenceNode {
		return false
	}
	for _, item := range v.Content {
		if item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" {
			return false
		}
	}
	return true
}
