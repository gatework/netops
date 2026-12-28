package bootstrap

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestLayoutPurposes(t *testing.T) {
	home := t.TempDir()
	l, err := ResolveLayout(Env{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if l.Root() != filepath.Join(home, ".gatework") {
		t.Fatal(l)
	}
	for _, name := range []string{"", "../other", "a/b", "."} {
		if _, err = l.Environment(name); err == nil {
			t.Fatalf("accepted environment %q", name)
		}
	}
	for _, name := range []string{"default", "prod"} {
		p, err := l.Environment(name)
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Join(l.Root(), "environments", name)
		for _, app := range []string{"netops", "wireless", "fabric", "swtele", "baseline", "firemon", "bam", "net-mcp"} {
			m, err := p.Module(app)
			if err != nil {
				t.Fatal(err)
			}
			for rel, got := range map[string]string{
				"data/environment.sqlite": m.Database(), "config/" + app + ".yml": m.ConfigFile(),
				"data/changes/" + app: m.Changes(), "data/collections/" + app + "/batches": m.Batches(),
				"data/configurations/" + app: m.Configurations(), "data/observations/" + app: m.Observations(),
				"data/jobs/" + app: m.Jobs(), "data/events/" + app: m.Events(), "data/security/" + app: m.Security(),
				"data/recordings/" + app: m.Recordings(), "cache/" + app: m.Cache(), "logs/" + app: m.Logs(), "run/" + app: m.Run(),
				"data/snapshots/shared": m.Storage().Snapshots, "data/configurations/shared": m.Storage().Configurations,
			} {
				if got != filepath.Join(base, rel) {
					t.Errorf("%s %s: got %q for %q", app, name, got, rel)
				}
			}
			e := Env{App: app, Environ: map[string]string{"GATEWORK_HOME": l.Root(), "GATEWORK_ENVIRONMENT": name}}
			if e.Paths("") != m || e.ConfigPath() != m.ConfigFile() || e.DatabaseTarget("") != m.Database() || e.SharedDir(LeaseArea) != l.LeaseRoot() {
				t.Fatal("inconsistent invocation paths")
			}
		}
	}
	if _, err = os.Stat(l.Root()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("pure lookup created files")
	}
}

func TestLayoutDiscoveryAndConfinement(t *testing.T) {
	root := t.TempDir()
	e := Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": root, "GATEWORK_ENVIRONMENT": "lab"}}
	m := e.Paths("")
	if err := os.Chmod(e.DataRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.DataRoot(), "gatework.yml"), []byte("layout_version: 4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.Config(), 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("netops.yml", "environment: wrong")
	write(m.ConfigFile(), "{}")
	write(filepath.Join(m.Config(), "environment.yml"), "inventory: inventory.yml\nenv_file: ../secrets/devices.env\n")
	doc, err := e.ReadSettings(t.Context(), "", false)
	if err != nil || doc.Path != m.ConfigFile() {
		t.Fatal(doc.Path, err)
	}
	profile, err := e.ReadEnvironment(t.Context(), "", "")
	if err != nil || profile.CacheDir != m.SharedCache() || profile.EnvFile != filepath.Join(m.Secrets(), "devices.env") {
		t.Fatal(err)
	}
	write(filepath.Join(m.Config(), ".env"), "TEST_IGNORE=wrong")
	vars, err := e.LoadCredentials(t.Context(), doc.Path, "", false)
	if err != nil || vars["TEST_IGNORE"] != "" {
		t.Fatal("discovered adjacent credentials", err)
	}
	if _, err = e.ReadSettings(t.Context(), "netops.yml", false); err == nil {
		t.Fatal("accepted unmanaged config")
	}
	write(m.ConfigFile(), "environment: other")
	if _, err = e.ReadSettings(t.Context(), "", false); err == nil {
		t.Fatal("accepted module environment")
	}
	write(filepath.Join(m.Config(), "environment.yml"), "inventory: ../../other/inventory.yml\n")
	if _, err = e.ReadEnvironment(t.Context(), "", ""); err == nil {
		t.Fatal("accepted escaped inventory")
	}
	if err = os.Symlink(t.TempDir(), filepath.Join(m.Config(), "linked")); err != nil {
		t.Fatal(err)
	}
	if err = e.CheckConfigPath(filepath.Join(m.Config(), "linked", "missing")); err == nil {
		t.Fatal("followed link")
	}
	l, _ := ResolveLayout(e)
	if err = l.CheckEnvironment("LAB"); err == nil {
		t.Fatal("case-insensitive alias accepted")
	}
	if err = os.MkdirAll(m.Collections(), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("../../other", filepath.Join(m.Collections(), "latest")); err != nil {
		t.Fatal(err)
	}
	if err = l.CheckModule("lab", e.App); err == nil {
		t.Fatal("escaped latest")
	}
}

func TestStorageProfileBindsIndependentStores(t *testing.T) {
	root := filepath.Join(t.TempDir(), "fresh")
	env := Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": root}}
	profile, err := env.StorageProfile("lab")
	if err != nil {
		t.Fatal(err)
	}
	m := env.Paths("lab")
	want := StoragePaths{Cache: m.SharedCache(), Snapshots: m.SharedSnapshots(), Configurations: m.SharedConfigurations()}
	if profile.CacheDir != want.Cache || profile.Storage() != want {
		t.Fatal(profile.Storage())
	}
	// A standalone SDK path can happen to have the same shape. It must never
	// be promoted to a managed installation based on its spelling.
	legacy := Environment{CacheDir: want.Cache}
	if got := legacy.Storage(); got.Snapshots != filepath.Join(want.Cache, "snapshots") || got.Configurations != filepath.Join(want.Cache, "configurations") {
		t.Fatal(got)
	}
	if _, err = env.StorageProfile("../other"); err == nil {
		t.Fatal("accepted invalid environment")
	}
	if _, err = os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("resolved storage created files", err)
	}
}

func TestLayoutRejectsUnregisteredAndDuplicatePurposes(t *testing.T) {
	l, err := ResolveLayout(Env{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, specs := range [][]ModuleSpec{
		{{Name: "sample", Purposes: []Purpose{"arbitrary"}}},
		{{Name: "sample", Purposes: []Purpose{Cache, Cache}}},
		{{Name: "sample"}, {Name: "sample"}},
	} {
		if _, err = l.Locations("test", specs); err == nil {
			t.Error("accepted", specs)
		}
	}
}

func TestManagedKnownHosts(t *testing.T) {
	t.Parallel()
	e := Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": t.TempDir(), "GATEWORK_ENVIRONMENT": "lab"}}
	m := e.Paths("")
	if err := os.Chmod(e.DataRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.DataRoot(), "gatework.yml"), []byte("layout_version: 4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.Config(), 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := e.ManagedKnownHosts(""); err != nil || got != m.KnownHosts() {
		t.Fatal(got, err)
	}
	if got, err := (Env{}).ManagedKnownHosts(""); err != nil || got != "" {
		t.Fatal("legacy fallback", got, err)
	}
	if _, err := e.ManagedKnownHosts(filepath.Join(t.TempDir(), "hosts")); err == nil {
		t.Fatal("accepted external file")
	}
	for _, tc := range []struct {
		policy, hosts     string
		implicit, invalid bool
	}{
		{"strict", "", true, false}, {"accept-new", "", true, false}, {"replace", "", false, true},
		{"replace", "known_hosts", false, false}, {"strict", "custom", false, false},
	} {
		body := "ssh:\n  host_key_policy: " + tc.policy + "\n  known_hosts: " + tc.hosts + "\n"
		if err := os.WriteFile(filepath.Join(m.Config(), "environment.yml"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		profile, err := e.ReadEnvironment(t.Context(), "", "")
		if tc.invalid {
			if err == nil {
				t.Fatal("accepted implicit replacement")
			}
			continue
		}
		want := m.KnownHosts()
		if tc.hosts != "" {
			want = filepath.Join(m.Config(), tc.hosts)
		}
		if err != nil || profile.SSH.KnownHosts != want || profile.KnownHostsDefaulted() != tc.implicit {
			t.Fatalf("%+v: %v %v", tc, profile, err)
		}
	}
	if err := os.Symlink(t.TempDir(), m.KnownHosts()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ManagedKnownHosts(""); err == nil {
		t.Fatal("followed trust file link")
	}
}

func TestLayoutRejectsUnexpectedLeafTypes(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		path        string
		module, dir bool
	}{
		{"secrets", false, false}, {"config/known_hosts", false, true}, {"config/environment.yml", false, true},
		{"data/environment.sqlite", false, true}, {"data/snapshots/shared", false, false}, {"data/changes/netops/plans", true, false},
		{"config/netops.yml", true, true}, {"data/changes/netops/journal.sqlite", true, true}, {"cache/netops", true, false},
	} {
		t.Run(item.path, func(t *testing.T) {
			t.Parallel()
			l := Layout{root: t.TempDir()}
			p, err := l.Environment("lab")
			if err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(p.Dir, item.path)
			if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
				t.Fatal(err)
			}
			if item.dir {
				err = os.Mkdir(dest, 0700)
			} else {
				err = os.WriteFile(dest, nil, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if item.module {
				err = l.CheckModule("lab", "netops")
			} else {
				err = l.CheckEnvironment("lab")
			}
			if !errors.Is(err, ErrConfig) {
				t.Fatal("invalid leaf type", err)
			}
		})
	}
}
