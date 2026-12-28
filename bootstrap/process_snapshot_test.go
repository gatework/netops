package bootstrap

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestInvocationFreezesRootForLoggerAndProfile(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"GATEWORK_ENVIRONMENT", "GATEWORK_MODULE", "GATEWORK_LOG_LEVEL", "GATEWORK_CONFIG_HOME", "GATEWORK_DATA_HOME", "GATEWORK_LEASES_DIR", "GATEWORK_COLLECTIONS_DIR", "WIRELESS_CACHE", "EXPECT_RECORD_DIR", "NETOPS_DIRECTORY"} {
		t.Setenv(k, "")
	}
	t.Setenv("GATEWORK_HOME", root)
	e := Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": root}}
	cfg := e.Paths("lab").Config()
	if err := os.MkdirAll(cfg, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "gatework.yml")
	if err := os.WriteFile(file, []byte("layout_version: 4\ndefault_environment: lab\ncollect: {parallel: 23}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "environment.yml"), []byte("inventory: devices.yml\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := ProcessOptions{Command: "collect"}
	ctx, err := opts.StartContext(t.Context(), "netops")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "environment.yml"), []byte("collect: {parallel: 4}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("layout_version: 99\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, closeLog, err := opts.LoggerContext(ctx, io.Discard, "netops", "info")
	if err != nil {
		t.Fatal(err)
	}
	closeLog()
	p, err := e.ReadEnvironment(ctx, "lab", "")
	if err != nil {
		t.Fatal(err)
	}
	limits, err := p.ResolveCollection("netops", 0)
	if err != nil || limits.Parallel != 23 {
		t.Fatalf("limits %+v err %v", limits, err)
	}
	if _, err := e.ReadEnvironment(t.Context(), "lab", ""); err == nil {
		t.Fatal("snapshot leaked to independent invocation")
	}
}

func TestMissingImplicitEnvironmentStopsCollection(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := ResolveLayout(Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": root}})
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"collect", "watch", "backup.run", "exec.run", "backup.tftp", "backup.remote", "collect.retry-submit", "cache.refresh"} {
		if _, err = layout.preflight(t.Context(), "netops", cmd, ""); err == nil {
			t.Fatalf("%s accepted missing profile", cmd)
		}
	}
	if _, err = layout.preflight(t.Context(), "netops", "settings.show", ""); err != nil {
		t.Fatal(err)
	}
}
