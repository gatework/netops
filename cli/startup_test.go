package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
)

func startupCommands() *cobra.Command {
	root := &cobra.Command{Use: "app"}
	root.PersistentFlags().String("environment", "", "")
	root.PersistentFlags().StringP("label", "l", "", "")
	settings := &cobra.Command{Use: "settings"}
	settings.AddCommand(&cobra.Command{Use: "doctor"}, &cobra.Command{Use: "paths"})
	root.AddCommand(settings, &cobra.Command{Use: "collect"})
	Configure(root)
	return root
}

func TestProcessOptionsUsesCommandFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		cmd  string
		env  string
		set  bool
	}{
		{[]string{"help", "settings"}, "help", "", false},
		{[]string{"--format", "json", "help", "settings"}, "help", "", false},
		{[]string{"--format", "json", "settings", "paths"}, "settings.paths", "", false},
		{[]string{"settings", "--format", "json", "doctor", "--environment=lab"}, "settings.doctor", "lab", true},
		{[]string{"collect", "--environment", "stage"}, "collect", "stage", true},
		{[]string{"collect", "--environment="}, "collect", "", true},
		{[]string{"collect", "--environment", ""}, "collect", "", true},
		{[]string{"collect", "--label", "--environment=bad"}, "collect", "", false},
		{[]string{"collect", "-l", "--environment=bad"}, "collect", "", false},
		{[]string{"collect", "--", "--environment=bad"}, "collect", "", false},
	} {
		o := ProcessOptions(startupCommands, tc.args)
		if o.Command != tc.cmd || o.Environment != tc.env || o.EnvironmentSet != tc.set {
			t.Errorf("%v: %+v", tc.args, o)
		}
		if got := InvocationEnvironment(startupCommands, tc.args, "bound"); got != "bound" {
			t.Fatal("linked environment escaped its binding")
		}
	}
}

func TestProcessSelectionAndReadOnlyDiagnostics(t *testing.T) {
	root := filepath.Join(t.TempDir(), "home")
	for k, v := range map[string]string{
		"GATEWORK_HOME": root, "GATEWORK_ENVIRONMENT": "stage", "GATEWORK_MODULE": "", "GATEWORK_LOG_LEVEL": "",
		"GATEWORK_CONFIG_HOME": "", "GATEWORK_DATA_HOME": "", "GATEWORK_COLLECTIONS_DIR": "", "GATEWORK_LEASES_DIR": "",
		"WIRELESS_CACHE": "", "NETOPS_DIRECTORY": "", "EXPECT_RECORD_DIR": "",
	} {
		t.Setenv(k, v)
	}
	opts := ProcessOptions(startupCommands, []string{"--format", "json", "settings", "paths"})
	if err := opts.Start("app"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("path query created root")
	}
	for _, name := range []string{"lab", "stage"} {
		dir := filepath.Join(root, "environments", name, "config")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "environment.yml"), []byte("inventory: inventory.yml\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "gatework.yml"), []byte("layout_version: 4\ndefault_environment: lab\nlogging: {file: {enabled: true}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"collect", "--environment="}, {"collect", "--environment", ""}, {"collect", "--environment", "missing"}} {
		err := ProcessOptions(startupCommands, args).Start("app")
		field, ok := errors.AsType[bootstrap.FieldError](err)
		if !ok || field != "environment" {
			t.Fatalf("%v: expected environment issue, got %v", args, err)
		}
	}
	for _, args := range [][]string{{"--format", "json", "settings", "doctor"}, {"settings", "paths", "--json"}} {
		t.Setenv("GATEWORK_ENVIRONMENT", "stage")
		opts := ProcessOptions(startupCommands, args)
		if err := opts.Start("app"); err != nil {
			t.Fatal(err)
		}
		logger, closeLog, err := opts.Logger(io.Discard, "app", os.Getenv("GATEWORK_LOG_LEVEL"))
		if err != nil {
			t.Fatal(err)
		}
		logger.Info("probe")
		closeLog()
		if _, err := os.Stat(filepath.Join(root, "environments", "stage", "logs")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%v wrote logs", args)
		}
	}
	for _, tc := range []struct {
		process string
		args    []string
		want    string
	}{
		{"stage", []string{"collect"}, "stage"},
		{"stage", []string{"collect", "--environment", "lab"}, "lab"},
		{"", []string{"collect"}, "lab"},
	} {
		t.Setenv("GATEWORK_ENVIRONMENT", tc.process)
		if err := ProcessOptions(startupCommands, tc.args).Start("app"); err != nil {
			t.Fatal(err)
		}
		if got := os.Getenv("GATEWORK_ENVIRONMENT"); got != tc.want {
			t.Fatalf("%v: got %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestProcessOptionsRecognizesCobraVersion(t *testing.T) {
	t.Parallel()
	factory := func() *cobra.Command { return &cobra.Command{Use: "tool", Version: "v1.0.0"} }
	for _, flag := range []string{"--version", "-v"} {
		if got := ProcessOptions(factory, []string{flag}); got.Command != "version" {
			t.Fatalf("%s: %+v", flag, got)
		}
	}
}

func TestExcludedOptionPrecedesStartup(t *testing.T) {
	t.Parallel()
	commands := func() *cobra.Command {
		root := startupCommands()
		root.PersistentFlags().Bool("live", false, "")
		group, _, err := root.Find([]string{"settings"})
		if err != nil {
			t.Fatal(err)
		}
		ExcludeInheritedFlags(group, "live")
		return root
	}
	opts, err := processOptions(commands, []string{"--live", "settings", "doctor"})
	if !errors.Is(err, ErrUsage) || opts.Command != "settings.doctor" || opts.Acquisition {
		t.Fatalf("invalid live request selected startup: %+v %v", opts, err)
	}
	opts, err = processOptions(commands, []string{"settings", "doctor", "--help", "--live"})
	if err != nil || opts.Command != "help" {
		t.Fatalf("rejected a help request: %+v %v", opts, err)
	}
}
