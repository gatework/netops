package bootstrap_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
)

func settingsFixture(t *testing.T, root, profile string) bootstrap.Env {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	e := bootstrap.Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": dir, "GATEWORK_ENVIRONMENT": "prd"}}
	if err := os.MkdirAll(e.ConfigDir(), 0700); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{filepath.Join(dir, "gatework.yml"): root, filepath.Join(e.ConfigDir(), "environment.yml"): profile} {
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestManagedCollectionPolicy(t *testing.T) {
	t.Parallel()
	e := settingsFixture(t, "layout_version: 4\ncollect: {parallel: 50, device_timeout: 5m}\nssh: {login_timeout: 15s, command_timeout: 30s}\nfreshness: {running_config: 24h}\n", `inventory: devices.yml
env_file: ../secrets/private.env
ssh: {command_timeout: 13s}
collect:
  max_parallel: 50
  modules:
    fabric: {parallel: 20}
    wireless: {parallel: 10, device_timeout: 1m}
`)
	p, err := e.ReadEnvironment(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if p.ConfigTTL != 24*time.Hour || p.RuntimeTTL != 10*time.Minute || p.SSH.LoginTimeout != 15*time.Second || p.SSH.CommandTimeout != 13*time.Second {
		t.Fatal("deadline or freshness inheritance")
	}
	for _, tt := range []struct {
		module              string
		explicit, want, def int
		src                 string
	}{
		{"swtele", 0, 50, 50, "gatework.yml"}, {"netops", 0, 50, 50, "gatework.yml"}, {"fabric", 0, 20, 20, "environment.yml:collect.modules.fabric"}, {"wireless", 0, 10, 10, "environment.yml:collect.modules.wireless"}, {"wireless", 26, 26, 10, "--parallel"}, {"fabric", 88, 50, 20, "--parallel"}, {"baseline", 3, 3, 50, "--parallel"}, {"firemon", 0, 50, 50, "gatework.yml"},
	} {
		got, err := p.ResolveCollection(tt.module, tt.explicit)
		if err != nil || got.Parallel != tt.want || got.ModuleParallel != tt.def || got.Source != tt.src {
			t.Fatalf("%+v: %+v %v", tt, got, err)
		}
		if (tt.module == "wireless") != (got.DeviceTimeout == time.Minute) {
			t.Fatal(got)
		}
		if (tt.explicit > 50) != (len(got.Limits) == 1) {
			t.Fatal(got.Limits)
		}
		b, err := json.Marshal(got)
		if err != nil || strings.Contains(string(b), "private.env") || strings.Contains(string(b), "devices.yml") || !strings.Contains(string(b), `"command_timeout":"13s"`) {
			t.Fatal("unusable diagnostics", err)
		}
	}
	if _, err := os.Stat(p.Paths.AdmissionDir()); !os.IsNotExist(err) {
		t.Fatal("resolution created state")
	}
}

func TestManagedPolicyRejectsAmbiguousInputs(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ root, env string }{
		{"layout_version: 3", "{}"}, {"layout_version: 4\ncollect: {parallel: 0}", "{}"}, {"layout_version: 4\ncollect: {parallel: 1.5}", "{}"},
		{"layout_version: 4\ncollect: {parallel: null}", "{}"}, {"layout_version: 4\nssh: {port: 22}", "{}"},
		{"layout_version: 4", "runtime_ttl: 24h"}, {"layout_version: 4", "collect: {max_parallel: 501}"},
		{"layout_version: 4", "collect: {modules: {swteel: {parallel: 9}}}"}, {"layout_version: 4", "collect: {parallel: 0}"},
		{"layout_version: 4", "ssh: {login_timeout: 0s}"}, {"layout_version: 4", "freshness: {runtime: 0s}"},
	} {
		e := settingsFixture(t, tt.root, tt.env)
		if _, err := e.ReadEnvironment(t.Context(), "", ""); err == nil {
			t.Errorf("accepted %+v", tt)
		}
	}
	for _, field := range []string{"parallel", "ssh", "workers", "collect", "runtime_ttl", "timeout"} {
		if err := bootstrap.CheckModuleSettings([]byte(field + ": null")); err == nil {
			t.Errorf("accepted %s", field)
		}
	}
}

func TestReuseAgeCapsAllRequiredEvidence(t *testing.T) {
	t.Parallel()
	p := bootstrap.ResolvedCollection{RuntimeTTL: time.Minute, ConfigTTL: time.Hour}
	for _, tc := range []struct {
		requested       time.Duration
		runtime, config bool
		want            time.Duration
	}{
		{0, true, true, 0},
		{time.Second, true, true, time.Second},
		{2 * time.Hour, false, true, time.Hour},
		{2 * time.Hour, true, false, time.Minute},
		{2 * time.Hour, true, true, time.Minute},
		{2 * time.Hour, false, false, 2 * time.Hour},
	} {
		if got := p.ReuseAge(tc.requested, tc.runtime, tc.config); got != tc.want {
			t.Fatalf("ReuseAge(%v,%t,%t) = %v, want %v", tc.requested, tc.runtime, tc.config, got, tc.want)
		}
	}
}
