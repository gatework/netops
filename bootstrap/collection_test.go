package bootstrap_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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
	if p.ConfigTTL != 24*time.Hour || p.RuntimeTTL != 2*time.Hour || p.SSH.LoginTimeout != 15*time.Second || p.SSH.CommandTimeout != 13*time.Second {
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
		{"layout_version: 4", "runtime_ttl: 0s"}, {"layout_version: 4", "collect: {max_parallel: 501}"},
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

func TestRefreshAndHistoryPolicy(t *testing.T) {
	t.Parallel()
	defaults, err := (*bootstrap.Environment)(nil).ResolveCollection("netops", 0)
	if err != nil || defaults.RefreshMode != "offline" || defaults.FastTTL != 30*time.Minute || defaults.RuntimeTTL != 2*time.Hour || defaults.ConfigTTL != 48*time.Hour || defaults.RetryAfter != 2*time.Minute || defaults.ConfigVersions != 3 {
		t.Fatal(defaults, err)
	}
	e := settingsFixture(t, "layout_version: 4\nrefresh: {mode: auto, retry_after: 3m}\nfreshness: {fast: 4m}\n", "inventory: devices.yml\nhistory: {config_versions: 5}\nfreshness: {runtime: 2m}\n")
	p, err := e.ReadEnvironment(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := p.ResolveCollection("swtele", 0)
	if err != nil || policy.FastTTL != 2*time.Minute || policy.RetryAfter != 3*time.Minute || policy.ConfigVersions != 5 || p.AutomaticAge(true, false) != 2*time.Minute || p.AutomaticAge(false, true) != 48*time.Hour || policy.ReuseAge(0, true, true) != 0 {
		t.Fatal(err, policy)
	}
	for _, bad := range []string{"refresh: {mode: live}", "refresh: {retry_after: 0s}", "freshness: {fast: -2m}", "history: {config_versions: 0}", "history: {config_versions: 1.5}"} {
		e := settingsFixture(t, "layout_version: 4\n", "inventory: devices.yml\n"+bad)
		if _, err := e.ReadEnvironment(t.Context(), "", ""); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestResolvedCollectionArchiveRoundTrip(t *testing.T) {
	t.Parallel()
	policy, err := (*bootstrap.Environment)(nil).ResolveCollection("netops", 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	var got bootstrap.ResolvedCollection
	decode := func(b []byte) error {
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		return d.Decode(&got)
	}
	if err := decode(b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, policy) {
		t.Fatal("resolved limits changed on disk")
	}
	for _, bad := range []string{`{"fast":"invalid"}`, `{"other":1}`, `{"runtime":"-1h"}`} {
		if decode([]byte(bad)) == nil || !reflect.DeepEqual(got, policy) {
			t.Fatal("non-atomic decode", bad)
		}
	}
}

func TestLegacyLayout4Defaults(t *testing.T) {
	t.Parallel()
	env := settingsFixture(t, "layout_version: 4\n", "runtime_ttl: 10m\nconfig_ttl: 24h\n")
	file := filepath.Join(env.ConfigDir(), "baseline.yml")
	if err := os.WriteFile(file, []byte("parallel: 7\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := env.ReadEnvironment(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := p.ExplainCollection(t.Context(), "baseline", 0, false)
	if err != nil || resolved.Parallel != 7 || resolved.RuntimeTTL != 10*time.Minute || resolved.ConfigTTL != 24*time.Hour || resolved.Source != "baseline.yml:parallel" || resolved.Sources["freshness.runtime"] != "environment.yml:runtime_ttl" {
		t.Fatal(resolved, err)
	}
	standard, err := p.ExplainCollection(t.Context(), "baseline", 0, true)
	if err != nil || standard.Parallel != bootstrap.DefaultParallel {
		t.Fatal(standard, err)
	}
	for _, s := range []string{"0", "501", "-1", "1.0", "true", "null", "'5'"} {
		if bootstrap.CheckModuleSettings([]byte("parallel: "+s)) == nil {
			t.Fatal(s)
		}
	}
}
