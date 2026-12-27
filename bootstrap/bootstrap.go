package bootstrap

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/joho/godotenv"
	"go.yaml.in/yaml/v3"
)

// MaxFileBytes bounds configuration and credentials files.
const MaxFileBytes = 1 << 20

// ReadFile reads a bounded regular file (at most MaxFileBytes). A missing
// file is reported with found=false when missingOK.
func ReadFile(ctx context.Context, path string, missingOK bool) (body []byte, found bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	f, err := os.Open(path)
	if err != nil {
		if missingOK && errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%w: %s is not a regular file", ErrConfig, path)
	}
	body, err = io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, false, err
	}
	if len(body) > MaxFileBytes {
		return nil, false, fmt.Errorf("%w: %s exceeds %d bytes", ErrConfig, path, MaxFileBytes)
	}
	return body, true, nil
}

// ConfigHome is the directory, relative to the home directory, that holds
// every gatework tool's configuration file <app>.yml.
const ConfigHome = ".gatework"

// DataHome is the default shared data root, relative to the home directory.
const DataHome = ".local/share/gatework"

// ErrConfig reports an invalid configuration or environment file.
var ErrConfig = errors.New("bootstrap: invalid configuration")

// Env is the process context a tool starts from, injected for testing.
type Env struct {
	App     string            // lowercase tool name, such as "wireless"
	Environ map[string]string // the process environment
	Home    string            // the user's home directory
}

// Environ converts os.Environ-style pairs to a map.
func Environ(pairs []string) map[string]string {
	out := make(map[string]string, len(pairs))
	for _, e := range pairs {
		if k, v, ok := strings.Cut(e, "="); ok {
			out[k] = v
		}
	}
	return out
}

// Discover looks only in the selected environment for managed invocations.
// The legacy SDK searches the following locations:
// $<APP>_CONFIG, ./<app>.yml, then ConfigPath. An explicit $<APP>_CONFIG is
// returned even when missing, so that the read reports it.
func (e Env) Discover() string {
	if e.Managed() {
		p := e.ConfigPath()
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return p
		}
		return ""
	}
	if p := e.Environ[strings.ToUpper(e.App)+"_CONFIG"]; p != "" {
		return ResolvePath(p, ".", e.Home)
	}
	candidates := []string{e.App + ".yml"}
	if p := e.ConfigPath(); p != "" {
		candidates = append(candidates, p)
	}
	for _, p := range candidates {
		if info, err := os.Lstat(p); err == nil && (info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
			return p
		}
	}
	return ""
}

// ConfigDir returns the selected configuration directory without creating it.
func (e Env) ConfigDir() string {
	if e.Managed() {
		if dir := e.EnvironmentDir(""); dir != "" {
			return filepath.Join(dir, "config")
		}
		return ""
	}
	return e.root("GATEWORK_CONFIG_HOME", ConfigHome)
}

// DataRoot isolates all runtime data from the earlier storage formats.
// It is the installation root in managed mode and the data root in legacy mode.
func (e Env) DataRoot() string {
	if e.Managed() {
		l, _ := ResolveLayout(e)
		return l.Root()
	}
	return VersionedDir(e.root("GATEWORK_DATA_HOME", DataHome))
}

// VersionedDir resolves a caller-supplied private data root for netops v2.
// Pass the original setting, never the result of Env.DataRoot or Env.ToolDir.
func VersionedDir(root string) string {
	if root == "" {
		return ""
	}
	return filepath.Join(root, "v2")
}

// ConfigPath returns the default tool settings file, whether or not it exists.
func (e Env) ConfigPath() string {
	if dir := e.ConfigDir(); dir != "" && environmentName.MatchString(e.App) {
		return filepath.Join(dir, e.App+".yml")
	}
	return ""
}

// EnvironmentDir returns the shared data directory for the named environment.
// An empty name uses GATEWORK_ENVIRONMENT, then default. Invalid names yield "".
func (e Env) EnvironmentDir(name string) string {
	name = cmp.Or(name, e.Environ["GATEWORK_ENVIRONMENT"], "default")
	if root := e.DataRoot(); root != "" && environmentName.MatchString(name) {
		return filepath.Join(root, "environments", name)
	}
	return ""
}

// ToolDir returns this tool's private directory in the given environment.
func (e Env) ToolDir(environment string) string {
	if e.Managed() {
		return e.Paths(environment).Collections()
	}
	if dir := e.EnvironmentDir(environment); dir != "" && environmentName.MatchString(e.App) {
		return filepath.Join(dir, "tools", e.App)
	}
	return ""
}

// ChangeRoot binds change records to the same runtime root as the module's
// evidence. A legacy installation may supply only GATEWORK_DATA_HOME.
func (e Env) ChangeRoot(environment string) string {
	if e.Managed() {
		return e.Paths(environment).Changes()
	}
	if dir := e.ToolDir(environment); dir != "" {
		return filepath.Join(dir, "changes")
	}
	return ""
}

// DataDir returns the tool directory in the process's default environment.
func (e Env) DataDir() string { return e.ToolDir("") }

// CollectionDir returns DataDir unless GATEWORK_COLLECTIONS_DIR specifies
// a different parent for every tool's collections.
func (e Env) CollectionDir() string {
	if e.Managed() {
		return e.Paths("").Collections()
	}
	if !environmentName.MatchString(e.App) {
		return ""
	}
	if root := e.Environ["GATEWORK_COLLECTIONS_DIR"]; root != "" {
		v := VersionedDir(ResolvePath(root, ".", e.Home))
		if v == "" {
			return ""
		}
		return filepath.Join(v, e.App)
	}
	return e.DataDir()
}

// LeaseArea is the SharedDir every tool keeps device leases in, so that a
// change by one tool excludes changes by the others.
const LeaseArea = "leases"

// SharedDir returns a shared area under DataRoot. Cache and snapshots belong
// to the selected environment. GATEWORK_LEASES_DIR can override the common leases.
func (e Env) SharedDir(name string) string {
	if e.Managed() {
		l, err := ResolveLayout(e)
		if err != nil {
			return ""
		}
		if name == LeaseArea {
			return l.LeaseRoot()
		}
		p, err := l.Environment(e.EnvironmentName(nil))
		if err != nil {
			return ""
		}
		switch name {
		case "cache":
			return p.SharedCache()
		case "snapshots":
			return p.SharedSnapshots()
		case "configurations":
			return p.SharedConfigurations()
		}
		return ""
	}
	if !environmentName.MatchString(name) {
		return ""
	}
	if name == "cache" || name == "snapshots" {
		if dir := e.EnvironmentDir(""); dir != "" {
			return filepath.Join(dir, name)
		}
		return ""
	}
	if p := e.Environ["GATEWORK_"+strings.ToUpper(name)+"_DIR"]; p != "" {
		return VersionedDir(ResolvePath(p, ".", e.Home))
	}
	root := e.DataRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, name)
}

func (e Env) root(key, fallback string) string {
	if p := e.Environ[key]; p != "" {
		if e.Home == "" && (p == "~" || strings.HasPrefix(p, "~/")) {
			return ""
		}
		return ResolvePath(p, ".", e.Home)
	}
	if e.Home == "" {
		return ""
	}
	return filepath.Join(e.Home, filepath.FromSlash(fallback))
}

// ResolvePath expands "~" and "~/..." with home and makes a relative path
// relative to base. A process-relative base is resolved to an absolute path.
func ResolvePath(p, base, home string) string {
	switch {
	case p == "":
		return ""
	case p == "~" && home != "":
		return home
	case strings.HasPrefix(p, "~/") && home != "":
		return filepath.Join(home, p[2:])
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	}
	if base == "." || base == "" {
		abs, err := filepath.Abs(p)
		if err != nil {
			return ""
		}
		return abs
	}
	return filepath.Join(base, p)
}

// DecodeYAML decodes one YAML document into v, rejecting unknown keys. An
// empty document leaves v unchanged.
func DecodeYAML(body []byte, v any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %w", ErrConfig, err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: expected one YAML document", ErrConfig)
	}
	return nil
}

// ReadYAML reads a bounded file and decodes it strictly. A missing file is
// reported with found=false when missingOK.
func ReadYAML(ctx context.Context, path string, missingOK bool, v any) (found bool, err error) {
	body, found, err := ReadFile(ctx, path, missingOK)
	if err != nil {
		return false, fmt.Errorf("bootstrap: read %s: %w", path, err)
	}
	if !found {
		return false, nil
	}
	if err := DecodeYAML(body, v); err != nil {
		return true, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}

// LoadEnv reads the credentials file and overlays the process environment.
// Managed credentials default to secrets/devices.env. Legacy SDK invocations
// can load .env beside the configuration.
// It must not be accessible to group or others.
func LoadEnv(ctx context.Context, explicit, configPath string, process map[string]string) (map[string]string, error) {
	if env, ok := ctx.Value(credentialSourceKey{}).(map[string]string); ok {
		return maps.Clone(env), nil
	}
	path := explicit
	if process["GATEWORK_HOME"] != "" {
		e := Env{App: "netops", Environ: process, Home: process["HOME"]}
		if path == "" && configPath != "" {
			path = filepath.Join(e.Paths("").Secrets(), "devices.env")
		}
		if path != "" {
			if err := e.checkUnder(e.Paths("").Secrets(), path); err != nil {
				return nil, FieldError("env_file")
			}
		}
	} else if path == "" && configPath != "" {
		path = filepath.Join(filepath.Dir(configPath), ".env")
	}
	merged := map[string]string{}
	if path != "" {
		info, err := os.Stat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist) && explicit == "":
		case err != nil:
			return nil, fmt.Errorf("bootstrap: credentials %s: %w", path, err)
		case info.Mode().Perm()&0o077 != 0:
			return nil, fmt.Errorf("%w: credentials %s must be mode 0600", ErrConfig, path)
		default:
			body, _, err := ReadFile(ctx, path, false)
			if err != nil {
				return nil, fmt.Errorf("bootstrap: credentials %s: %w", path, err)
			}
			if merged, err = godotenv.UnmarshalBytes(body); err != nil {
				// The dotenv parser can quote the unparsed credential in its error.
				return nil, fmt.Errorf("%w: invalid dotenv syntax in %s", ErrConfig, path)
			}
		}
	}
	maps.Copy(merged, process)
	return merged, nil
}

// Logger returns a text (or JSON) logger at level ("debug", "info",
// "warn", "error"; empty means "warn"). A nil writer discards.
func Logger(w io.Writer, level string, json bool) (*slog.Logger, error) {
	if w == nil {
		return slog.New(slog.DiscardHandler), nil
	}
	var l slog.Level
	if level == "" {
		level = "warn"
	}
	if err := l.UnmarshalText([]byte(level)); err != nil {
		return nil, fmt.Errorf("%w: log level %q", ErrConfig, level)
	}
	o := &slog.HandlerOptions{Level: l}
	if json {
		return slog.New(slog.NewJSONHandler(w, o)), nil
	}
	return slog.New(slog.NewTextHandler(w, o)), nil
}

// OperationLogger configures optional JSON diagnostics for personal entry points.
// The environment value is never reflected in an error.
func OperationLogger(w io.Writer, level string) (*slog.Logger, error) {
	switch level {
	case "", "off":
		return slog.New(slog.DiscardHandler), nil
	case "debug", "info", "warn", "error":
		return Logger(w, level, true)
	default:
		return nil, fmt.Errorf("%w: invalid GATEWORK_LOG_LEVEL", ErrConfig)
	}
}

// MaxActiveDevices bounds parallel device sessions.
const MaxActiveDevices = 500

// ErrDescriptors reports a file-descriptor limit too low for the requested
// parallelism.
var ErrDescriptors = errors.New("bootstrap: insufficient file descriptors")

// RequiredDescriptors estimates the descriptors needed for active parallel
// SSH sessions: each uses a PTY pair, pipes and the ssh process's files.
func RequiredDescriptors(active int) uint64 { return uint64(128 + 16*active) }

// limitMu serializes changes of the process-wide RLIMIT_NOFILE, which is
// itself global state.
var limitMu sync.Mutex

// PrepareFileLimit raises the soft descriptor limit toward the hard limit
// for active parallel sessions, or reports ErrDescriptors.
func PrepareFileLimit(ctx context.Context, active int) error {
	return prepare(ctx, active, getLimit, setLimit)
}

func prepare(ctx context.Context, active int, get func() (cur, hard uint64, err error), set func(cur, hard uint64) error) error {
	if active < 0 || active > MaxActiveDevices {
		return fmt.Errorf("%w: %d active devices", ErrConfig, active)
	}
	if err := ctx.Err(); err != nil || active == 0 {
		return err
	}
	limitMu.Lock()
	defer limitMu.Unlock()
	required := RequiredDescriptors(active)
	cur, hard, err := get()
	if err != nil {
		return fmt.Errorf("%w: read limit: %w", ErrDescriptors, err)
	}
	if cur >= required {
		return nil
	}
	if hard < required {
		return fmt.Errorf("%w: %d sessions need %d, hard limit is %d", ErrDescriptors, active, required, hard)
	}
	if err := set(required, hard); err != nil {
		return fmt.Errorf("%w: raise limit: %w", ErrDescriptors, err)
	}
	return nil
}
