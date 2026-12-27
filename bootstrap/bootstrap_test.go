package bootstrap_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/bootstrap"
)

func TestLoadEnv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "tool.yml")
	env := filepath.Join(dir, ".env")
	if err := os.WriteFile(env, []byte("NC_DEVICE_USERNAME=admin\nNC_DEVICE_PASSWORD=file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Establish the invalid mode even if the caller uses a restrictive umask.
	if err := os.Chmod(env, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := bootstrap.LoadEnv(t.Context(), "", cfg, nil); !errors.Is(err, bootstrap.ErrConfig) {
		t.Errorf("readable .env accepted: %v", err)
	}
	if err := os.Chmod(env, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := bootstrap.LoadEnv(t.Context(), "", cfg, map[string]string{"NC_DEVICE_PASSWORD": "process"})
	if err != nil || got["NC_DEVICE_USERNAME"] != "admin" || got["NC_DEVICE_PASSWORD"] != "process" {
		t.Errorf("env %v %v", got, err)
	}
	if err := os.WriteFile(env, []byte("PASSWORD='sensitive-test-value"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = bootstrap.LoadEnv(t.Context(), "", cfg, nil)
	if !errors.Is(err, bootstrap.ErrConfig) || strings.Contains(err.Error(), "sensitive-test-value") {
		t.Fatal("malformed credential must return a redacted configuration error")
	}
}

func TestDecodeYAML_strict(t *testing.T) {
	t.Parallel()
	var v struct {
		Workers int `yaml:"workers"`
	}
	if err := bootstrap.DecodeYAML([]byte("wrokers: 3"), &v); !errors.Is(err, bootstrap.ErrConfig) {
		t.Errorf("typo accepted: %v", err)
	}
}

func TestEnv_Discover(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	e0 := bootstrap.Env{App: "tool", Home: home, Environ: map[string]string{}}
	if got := e0.Discover(); got != "" {
		t.Errorf("Discover without a file = %q", got)
	}
	p := filepath.Join(home, ".gatework", "tool.yml")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	_ = os.WriteFile(p, nil, 0o600)
	e := bootstrap.Env{App: "tool", Home: home, Environ: map[string]string{}}
	if got := e.Discover(); got != p {
		t.Errorf("Discover = %q", got)
	}
	e.Environ["TOOL_CONFIG"] = "~/x.yml"
	if got := e.Discover(); got != filepath.Join(home, "x.yml") {
		t.Errorf("explicit = %q", got)
	}
}

func TestEnv_DataDir(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		env  bootstrap.Env
		want string
	}{
		{"home", bootstrap.Env{App: "tool", Home: "/home/ops"}, "/home/ops/.local/share/gatework/v2/environments/default/tools/tool"},
		{"xdg ignored", bootstrap.Env{App: "tool", Home: "/home/ops", Environ: map[string]string{"XDG_DATA_HOME": "/data"}},
			"/home/ops/.local/share/gatework/v2/environments/default/tools/tool"},
		{"no home", bootstrap.Env{App: "tool"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.env.DataDir(); got != tt.want {
				t.Errorf("DataDir = %q, want %q", got, tt.want)
			}
		})
	}
	if got := (bootstrap.Env{App: "tool", Home: "/home/ops"}).ConfigPath(); got != "/home/ops/.gatework/tool.yml" {
		t.Errorf("ConfigPath = %q", got)
	}
}

func ExampleResolvePath() {
	fmt.Println(bootstrap.ResolvePath("~/cache", "/etc/tool", "/home/ops"))
	fmt.Println(bootstrap.ResolvePath("cache", "/etc/tool", "/home/ops"))
	// Output:
	// /home/ops/cache
	// /etc/tool/cache
}

func TestCollectionDir(t *testing.T) {
	t.Parallel()
	env := bootstrap.Env{Home: "/home/ops", App: "tool"}
	if got := env.CollectionDir(); got != "/home/ops/.local/share/gatework/v2/environments/default/tools/tool" {
		t.Fatal(got)
	}
	env.Environ = map[string]string{"GATEWORK_COLLECTIONS_DIR": "~/captures"}
	if got := env.CollectionDir(); got != "/home/ops/captures/v2/tool" {
		t.Fatal(got)
	}
	if got := (bootstrap.Env{App: "tool"}).CollectionDir(); got != "" {
		t.Fatalf("unexpected working-directory fallback %q", got)
	}
	env.Home = ""
	env.Environ["GATEWORK_COLLECTIONS_DIR"] = "/srv/collections"
	if got := env.CollectionDir(); got != "/srv/collections/v2/tool" {
		t.Fatalf("explicit collection root without HOME = %q", got)
	}
	env.App = ""
	if got := env.CollectionDir(); got != "" {
		t.Fatalf("unnamed tool collection directory = %q", got)
	}
}

func TestEnvironmentRoots(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	conf, data := filepath.Join(work, "config"), filepath.Join(work, "data")
	e := bootstrap.Env{App: "tool", Environ: map[string]string{
		"GATEWORK_CONFIG_HOME": conf, "GATEWORK_DATA_HOME": data, "GATEWORK_ENVIRONMENT": "east",
	}}
	data = filepath.Join(data, "v2")
	east, west := filepath.Join(data, "environments", "east"), filepath.Join(data, "environments", "west")
	for _, p := range [][2]string{
		{e.ConfigDir(), conf}, {e.ConfigPath(), filepath.Join(conf, "tool.yml")}, {e.DataRoot(), data},
		{e.EnvironmentDir("west"), west}, {e.EnvironmentDir(""), east},
		{e.ToolDir("west"), filepath.Join(west, "tools", "tool")}, {e.DataDir(), filepath.Join(east, "tools", "tool")},
		{e.CollectionDir(), e.DataDir()}, {e.SharedDir(bootstrap.LeaseArea), filepath.Join(data, "leases")},
		{e.SharedDir("cache"), filepath.Join(east, "cache")}, {e.SharedDir("snapshots"), filepath.Join(east, "snapshots")},
		{e.EnvironmentDir("../outside"), ""}, {e.ToolDir("/outside"), ""},
	} {
		if p[0] != p[1] {
			t.Errorf("got %q, want %q", p[0], p[1])
		}
	}
	if _, err := e.ReadEnvironment(t.Context(), "west", ""); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing profile: %v", err)
	}
	if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 {
		t.Fatalf("resolving roots created files: %v, %v", entries, err)
	}
	dir := filepath.Join(conf, "environments")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "west.yml"), []byte("inventory: west-devices.yml\n"), 0600); err != nil {
		t.Fatal(err)
	}
	profile, err := e.ReadEnvironment(t.Context(), "west", "")
	if err != nil || profile.CacheDir != filepath.Join(west, "cache") || profile.Inventory != filepath.Join(dir, "west-devices.yml") {
		t.Fatalf("profile = %+v, err %v", profile, err)
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile read created data: %v", err)
	}
}

func TestEnv_SharedDir(t *testing.T) {
	t.Parallel()
	e := bootstrap.Env{App: "fabric", Home: "/home/ops", Environ: map[string]string{}}
	if got := e.SharedDir(bootstrap.LeaseArea); got != filepath.Join("/home/ops", ".local", "share", "gatework", "v2", "leases") {
		t.Errorf("SharedDir = %q", got)
	}
	e.Environ["GATEWORK_LEASES_DIR"] = "/srv/gatework/leases"
	if got := e.SharedDir(bootstrap.LeaseArea); got != "/srv/gatework/leases/v2" {
		t.Errorf("override = %q", got)
	}
}

func TestSuiteProfileSelection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	env := bootstrap.Env{App: "wireless", Home: root, Environ: map[string]string{"GATEWORK_CONFIG_HOME": root}}
	if err := os.WriteFile(filepath.Join(root, "netops.yml"), []byte("environment: lab\nenvironments:\n  lab:\n    inventory: lab.yml\n    runtime_ttl: 2h\n  east:\n    inventory: east.yml\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ flag, variable, want string }{{"", "", "lab"}, {"", "east", "east"}, {"lab", "east", "lab"}} {
		env.Environ["GATEWORK_ENVIRONMENT"] = tc.variable
		profile, err := env.ReadEnvironment(t.Context(), tc.flag, "")
		if err != nil || profile == nil || profile.Name != tc.want || profile.Inventory != filepath.Join(root, tc.want+".yml") {
			t.Fatalf("profile %v, err %v", profile, err)
		}
	}
}
