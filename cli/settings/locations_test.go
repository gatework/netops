package settings_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cli/settings"
)

func TestShowEnvironmentSelection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	config, data := filepath.Join(root, "config"), filepath.Join(root, "data")
	profiles := filepath.Join(config, "environments")
	if err := os.MkdirAll(profiles, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"explicit", "process", "document", "default"} {
		body := "inventory: " + name + ".yml.inventory\nenv_file: nonexistent-private-file\n"
		if err := os.WriteFile(filepath.Join(profiles, name+".yml"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, explicit, process, configured, source string }{
		{"explicit", "explicit", "process", "document", "flag"},
		{"process", "", "process", "document", "GATEWORK_ENVIRONMENT"},
		{"document", "", "", "document", "settings"},
		{"default", "", "", "", "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := bootstrap.Env{App: "example", Environ: map[string]string{
				"GATEWORK_CONFIG_HOME": config, "GATEWORK_DATA_HOME": data, "GATEWORK_ENVIRONMENT": tc.process,
			}}
			path := filepath.Join(t.TempDir(), "tool.yml")
			body := "environment: " + tc.configured + "\ninventory: standalone.yml\n"
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			// A settings view must not open the referenced inventory or credentials.
			settingsCmd := settings.Command(env, settings.Schema[struct{ Environment, Inventory string }])
			cmd := &cobra.Command{Use: "example"}
			cmd.PersistentFlags().String("environment", "unselected-flag-default", "")
			cmd.PersistentFlags().String("settings", "", "")
			cmd.AddCommand(settingsCmd)
			args := []string{"settings", "show", "--settings", path, "--json"}
			if tc.explicit != "" {
				args = append(args, "--environment", tc.explicit)
			}
			cmd.SetArgs(args)
			var out bytes.Buffer
			cmd.SetOut(&out)
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			var doc struct{ Result settings.Locations }
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(data, "v2")
			area := filepath.Join(root, "environments", tc.name)
			want := settings.Locations{
				Database: filepath.Join(root, tc.name+".sqlite"),
				Path:     path, Source: "flag", ConfigDir: config, ConfigDirSource: "GATEWORK_CONFIG_HOME",
				DataRoot: root, DataRootSource: "GATEWORK_DATA_HOME", Environment: tc.name, EnvironmentSource: tc.source,
				EnvironmentPath: filepath.Join(profiles, tc.name+".yml"), Inventory: filepath.Join(profiles, tc.name+".yml.inventory"),
				InventorySource: "environment", ToolDir: filepath.Join(area, "tools", "example"), ToolDirSource: "environment",
				CacheDir: filepath.Join(area, "cache"), CacheDirSource: "environment",
				SnapshotsDir: filepath.Join(area, "snapshots"), SnapshotsDirSource: "environment",
			}
			if doc.Result != want {
				t.Fatalf("locations = %+v, want %+v", doc.Result, want)
			}
			out.Reset()
			if err := doc.Result.WriteText(&out); err != nil {
				t.Fatal(err)
			}
			for _, value := range []string{want.Inventory, want.EnvironmentPath, want.ToolDir, want.CacheDir, want.SnapshotsDir, "(" + tc.source + ")"} {
				if !strings.Contains(out.String(), value) {
					t.Errorf("text omits %q: %s", value, &out)
				}
			}
			if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("view created the data root: %v", err)
			}
		})
	}
}

func TestDescribeStandaloneLocations(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home, config, data := filepath.Join(root, "home"), filepath.Join(root, "config"), filepath.Join(root, "data")
	doc := bootstrap.SettingsFile{Path: filepath.Join(root, "site", "example.yml"), Source: "flag", Body: []byte("inventory: files/devices.yml\n")}
	for _, tc := range []struct {
		name, home, config, configSource, data, dataSource, toolSource string
		environ                                                        map[string]string
	}{
		{"no home", "", "", "unavailable", "", "unavailable", "unavailable", nil},
		{"home defaults", home, filepath.Join(home, ".gatework"), "default", filepath.Join(home, ".local/share/gatework/v2"), "default", "default", nil},
		{"only config root", "", config, "GATEWORK_CONFIG_HOME", "", "unavailable", "unavailable", map[string]string{"GATEWORK_CONFIG_HOME": config}},
		{"only data root", "", "", "unavailable", filepath.Join(data, "v2"), "GATEWORK_DATA_HOME", "default", map[string]string{"GATEWORK_DATA_HOME": data}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := bootstrap.Env{App: "example", Home: tc.home, Environ: tc.environ}
			loc, err := settings.Describe(t.Context(), env, doc, "")
			if err != nil {
				t.Fatal(err)
			}
			if loc.ConfigDir != tc.config || loc.ConfigDirSource != tc.configSource || loc.DataRoot != tc.data || loc.DataRootSource != tc.dataSource ||
				loc.ToolDir != env.ToolDir("default") || loc.ToolDirSource != tc.toolSource || loc.Environment != "" || loc.EnvironmentPath != "" ||
				loc.EnvironmentSource != "none" || loc.CacheDir != "" || loc.CacheDirSource != "none" || loc.SnapshotsDir != "" || loc.SnapshotsDirSource != "none" ||
				loc.Inventory != filepath.Join(root, "site", "files", "devices.yml") || loc.InventorySource != "settings" {
				t.Fatalf("standalone locations: %+v", loc)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatalf("view created files: %v (%v)", entries, err)
			}
		})
	}
}

func TestDescribeReportsSelectionErrorsSafely(t *testing.T) {
	t.Parallel()
	env := bootstrap.Env{App: "example", Home: t.TempDir()}
	dir := filepath.Join(env.ConfigDir(), "environments")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lab.yml"), []byte("ssh: {port: do-not-print}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body string }{
		{"lab", ""}, {"missing", ""}, {"", "inventory: [do-not-print]"},
	} {
		_, err := settings.Describe(t.Context(), env, bootstrap.SettingsFile{Body: []byte(tc.body)}, tc.name)
		if !errors.Is(err, bootstrap.ErrConfig) || strings.Contains(err.Error(), "do-not-print") {
			t.Fatalf("unsafe or missing configuration error: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := settings.Describe(ctx, bootstrap.Env{}, bootstrap.SettingsFile{}, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled describe: %v", err)
	}
}
