package settings_test

import (
	"os"
	"path/filepath"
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
