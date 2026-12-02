package settings_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatework/netops/bootstrap"
	"github.com/gatework/netops/cli/settings"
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
