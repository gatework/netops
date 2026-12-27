// Package recording stores already-redacted terminal streams for operator
// applications. It does not handle raw traffic, credentials or device I/O.
package recording

import (
	"cmp"
	"errors"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gatework/netops/v2/internal/layout"
	"github.com/gatework/netops/v2/store/environment"
)

var (
	// ErrConfig is safe to report even when a setting contains a secret.
	ErrConfig = errors.New("recording: invalid configuration")
	// ErrWrite signals a required recording failure without exposing the data.
	ErrWrite = errors.New("recording: transcript unavailable")
)

// Target selects the application's versioned data root. A nonempty Module
// selects the environment database unless EXPECT_RECORD_DIR is set.
// Explicit directories are unversioned settings and receive a v2 subdirectory.
type Target struct {
	Root, Home          string
	Module, Environment string
}

type settings struct {
	formats  []string
	required bool
	limit    int64
	age      time.Duration
}

type sink func(session, label, format string, started time.Time) (io.WriteCloser, error)

// Recorder reads only the supplied effective settings. It returns a nil
// opener unless EXPECT_RECORD explicitly enables recording. An opener is
// safe to share and does not create streams until a session begins.
func (t Target) Recorder(env map[string]string) (func(string) (*Session, error), error) {
	enabled, err := parseSwitch(env["EXPECT_RECORD"])
	if err != nil {
		return nil, err
	}
	cfg, err := parseSettings(env)
	if cfg.required && !enabled {
		return nil, ErrConfig
	}
	if err != nil || !enabled {
		return nil, err
	}
	open, err := t.destination(env, cfg.age)
	if err != nil {
		return nil, err
	}
	return func(label string) (*Session, error) {
		return cfg.open(open, label, time.Now())
	}, nil
}

func (t Target) destination(env map[string]string, age time.Duration) (sink, error) {
	dir := env["EXPECT_RECORD_DIR"]
	if root := env["GATEWORK_HOME"]; root != "" {
		name := cmp.Or(t.Environment, env["GATEWORK_ENVIRONMENT"], "default")
		app := cmp.Or(t.Module, env["GATEWORK_MODULE"])
		if dir != "" || !filepath.IsAbs(root) || !filepath.IsLocal(name) || name == "." || filepath.Base(name) != name || !filepath.IsLocal(app) || app == "." || filepath.Base(app) != app {
			return nil, ErrConfig
		}
		p := layout.Environment{Dir: filepath.Join(root, "environments", name)}
		if t.Module != "" {
			return environment.TranscriptSink(p.Database(), name, t.Module, age), nil
		}
		return files((layout.Module{Environment: p, Name: app}).Recordings(), age), nil
	}
	if dir == "" && t.Module != "" {
		name := cmp.Or(t.Environment, env["GATEWORK_ENVIRONMENT"], "default")
		path, err := environment.Path(t.Root, name)
		if err != nil {
			return nil, ErrConfig
		}
		return environment.TranscriptSink(path, name, t.Module, age), nil
	}
	if dir == "" {
		if t.Root == "" {
			return nil, ErrConfig
		}
		return files(filepath.Join(t.Root, "expect"), age), nil
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home := cmp.Or(env["HOME"], t.Home)
		if home == "" {
			return nil, ErrConfig
		}
		dir = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(dir, "~"), "/"))
	}
	return files(filepath.Join(dir, "v2"), age), nil
}

func parseSwitch(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "off", "false", "f", "0", "no", "n":
		return false, nil
	case "on", "true", "t", "1", "yes", "y":
		return true, nil
	default:
		return false, ErrConfig
	}
}

func parseSettings(env map[string]string) (settings, error) {
	required, err := parseSwitch(env["EXPECT_RECORD_REQUIRED"])
	if err != nil {
		return settings{}, err
	}
	age, err := time.ParseDuration(cmp.Or(env["EXPECT_RECORD_MAX_AGE"], "720h"))
	if err != nil || age < 0 {
		return settings{}, ErrConfig
	}
	mb, err := strconv.ParseInt(cmp.Or(env["EXPECT_RECORD_MAX_SIZE"], "100"), 10, 64)
	if err != nil || mb < 0 || mb > math.MaxInt64>>20 {
		return settings{}, ErrConfig
	}
	cfg := settings{required: required, age: age, limit: cmp.Or(mb, 100) << 20}
	for name := range strings.SplitSeq(cmp.Or(env["EXPECT_RECORD_FORMATS"], "log,cast"), ",") {
		name = strings.ToLower(strings.TrimSpace(name))
		switch name {
		case "log", "cast", "jsonl":
			if !slices.Contains(cfg.formats, name) {
				cfg.formats = append(cfg.formats, name)
			}
		default:
			return settings{}, ErrConfig
		}
	}
	return cfg, nil
}
