package settings_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cli/settings"
)

func TestImportKeepsSourceDirectory(t *testing.T) {
	env := bootstrap.Env{App: "example", Home: t.TempDir()}
	path := filepath.Join(t.TempDir(), "source.yml")
	if err := os.WriteFile(path, []byte("name: local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	type config struct{ Name string }
	run := func(args ...string) error {
		cmd := settings.Command(env, settings.Schema[config])
		cmd.SetArgs(args)
		return cmd.ExecuteContext(t.Context())
	}
	if err := run("import", path, "--dry-run"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(env.ConfigPath()); !os.IsNotExist(err) {
		t.Fatalf("dry-run changed destination: %v", err)
	}
	for range 2 {
		if err := run("import", path); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := env.ReadSettings(t.Context(), "", false)
	target, resolveErr := filepath.EvalSymlinks(path)
	if resolveErr != nil || err != nil || doc.Path != target || doc.Source != "home" {
		t.Fatalf("import resolution: path=%q source=%q err=%v", doc.Path, doc.Source, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := run("validate"); err == nil {
		t.Fatal("broken import validated")
	}
}

func TestMachineReadableValidationAndUnknownCommand(t *testing.T) {
	env := bootstrap.Env{App: "example", Home: t.TempDir()}
	for _, args := range [][]string{{"--json", "validate"}, {"validate", "--json"}} {
		cmd := settings.Command(env, settings.Schema[struct{}])
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Schema string
			Result struct{ Valid bool }
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.Schema != "settings.validate.v1" || !doc.Result.Valid {
			t.Fatalf("%v: unexpected result %s (%v)", args, &out, err)
		}
	}
	cmd := settings.Command(env, settings.Schema[struct{}])
	cmd.SetArgs([]string{"typo"})
	if err := cmd.ExecuteContext(t.Context()); err == nil {
		t.Fatal("unknown settings command succeeded")
	}
}

func TestSnapshotSettingRequiresImportedID(t *testing.T) {
	type config struct {
		Snapshot string `yaml:"snapshot"`
	}
	check := settings.WithSnapshotIDs(settings.Schema[config], "snapshot")
	for _, body := range []string{"snapshot: ''", "snapshot: " + strings.Repeat("a", 64)} {
		if err := check([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := check([]byte("snapshot: /sensitive/local/path")); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatalf("unsafe directory diagnostic: %v", err)
	}
}

func TestShowReportsRootsWithoutCreatingStateOrPrintingSecrets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	conf, data := filepath.Join(root, "config"), filepath.Join(root, "data")
	env := bootstrap.Env{Home: filepath.Join(root, "home"), App: "tool", Environ: map[string]string{
		"GATEWORK_CONFIG_HOME": conf, "GATEWORK_DATA_HOME": data, "NC_DEVICE_PASSWORD": "private-process-value",
	}}
	show := func(args ...string) string {
		t.Helper()
		cmd := settings.Command(env, settings.Schema[struct{ Password string }])
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "private-") {
			t.Fatal("show exposed a credential")
		}
		return out.String()
	}
	var doc struct{ Result map[string]string }
	if err := json.Unmarshal([]byte(show("show", "--json")), &doc); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"config_dir": conf, "data_root": filepath.Join(data, "v2"),
		"config_dir_source": "GATEWORK_CONFIG_HOME", "data_root_source": "GATEWORK_DATA_HOME", "source": "defaults"} {
		if got := doc.Result[key]; got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
	show("--help")
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("viewing defaults created state: %v, %v", entries, err)
	}
	if err := os.Mkdir(conf, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env.ConfigPath(), []byte("password: private-file-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := show("show"); !strings.Contains(got, conf) || !strings.Contains(got, data) {
		t.Fatalf("text omitted roots: %s", got)
	}
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatalf("show created data root: %v", err)
	}
}

func TestResolvedCommandSeparatesSourceAndRuntime(t *testing.T) {
	t.Parallel()
	env := bootstrap.Env{App: "example", Home: t.TempDir()}
	path := filepath.Join(t.TempDir(), "settings.yml")
	if err := os.WriteFile(path, []byte("name: local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args            []string
		source, runtime int
	}{
		{[]string{"show"}, 0, 1},
		{[]string{"validate"}, 0, 1},
		{[]string{"validate", path}, 0, 1},
		{[]string{"validate", path, "--syntax-only"}, 1, 0},
		{[]string{"import", path, "--dry-run"}, 1, 0},
	} {
		var source, runtime int
		cmd := settings.ResolvedCommand(env, func(context.Context, bootstrap.SettingsFile) error {
			source++
			return nil
		}, func(*cobra.Command, bootstrap.SettingsFile) (settings.Locations, error) {
			runtime++
			return settings.Locations{}, nil
		})
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(tc.args)
		if err := cmd.ExecuteContext(t.Context()); err != nil || source != tc.source || runtime != tc.runtime {
			t.Fatalf("%v: source=%d runtime=%d err=%v", tc.args, source, runtime, err)
		}
	}
}
