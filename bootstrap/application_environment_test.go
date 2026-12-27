package bootstrap_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/bootstrap"
)

func TestApplicationEnvironmentPrecedence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := bootstrap.Env{App: "fabric", Home: dir, Environ: map[string]string{"GATEWORK_CONFIG_HOME": dir, "FABRIC_CONFIG": filepath.Join(dir, "fabric.yml")}}
	for file, content := range map[string]string{"netops.yml": "environment: suite\n", "fabric.yml": "environment: application\n"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ explicit, process, want string }{{"", "", "application"}, {"", "process", "process"}, {"flag", "process", "flag"}} {
		env.Environ["GATEWORK_ENVIRONMENT"] = tc.process
		actual, _, _, err := env.ApplicationEnvironment(t.Context(), tc.explicit)
		if err != nil || actual != tc.want {
			t.Fatalf("environment=%s, expected %s: %v", actual, tc.want, err)
		}
	}
}
