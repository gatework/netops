package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/term"
)

func TestCommandErrorsPreserveTheirCause(t *testing.T) {
	root := &cobra.Command{Use: "app", SilenceUsage: true, SilenceErrors: true, RunE: func(*cobra.Command, []string) error {
		t.Fatal("invalid flags reached handler")
		return nil
	}}
	root.Flags().Bool("online", false, "")
	root.Flags().Bool("offline", false, "")
	root.MarkFlagsMutuallyExclusive("online", "offline")
	cli.Configure(root)
	root.SetArgs([]string{"--online", "--offline"})
	if err := root.ExecuteContext(t.Context()); !errors.Is(err, cli.ErrUsage) {
		t.Fatalf("expected usage error, got %v", err)
	}
	reader, writer := io.Pipe()
	reader.Close()
	defer writer.Close()
	out := cli.CheckedWriter(writer)
	if _, err := io.WriteString(out, "result"); !errors.Is(err, io.ErrClosedPipe) || !errors.Is(out.Err(), err) {
		t.Fatalf("write %v, recorded %v", err, out.Err())
	}
}

func TestOutputContract(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		invalid bool
	}{
		{[]string{"--format", "json", "list"}, false},
		{[]string{"list", "--format", "json"}, false},
		{[]string{"list", "--format", "text", "--json"}, true},
		{[]string{"list", "--format", "unknown"}, true},
		{[]string{"typo"}, true},
	} {
		root := &cobra.Command{Use: "inventory", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().Bool("json", false, "输出 JSON")
		var run *cli.Invocation
		root.AddCommand(&cobra.Command{Use: "list", RunE: func(cmd *cobra.Command, _ []string) error {
			enabled, _ := cmd.Flags().GetBool("json")
			if !enabled {
				t.Fatal("JSON was not selected")
			}
			return run.WriteResult([]string(nil), nil)
		}})
		run = cli.Configure(root)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(tc.args)
		err := root.ExecuteContext(t.Context())
		if tc.invalid {
			if err == nil || out.Len() != 0 {
				t.Fatalf("%v: %v, %q", tc.args, err, &out)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Schema string
			Result []string
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.Schema != "inventory.list.v1" || doc.Result == nil {
			t.Fatalf("%v: %s", tc.args, &out)
		}
	}
}

func TestFormatFlagsSupportStandaloneCommands(t *testing.T) {
	for _, tt := range []struct {
		args []string
		fail bool
	}{
		{[]string{"read", "--format=json"}, false},
		{[]string{"--json", "read"}, false},
		{[]string{"read", "--format=json", "--json=false"}, true},
		{[]string{"read", "--format=unknown"}, true},
	} {
		root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
		var asJSON bool
		root.PersistentFlags().BoolVar(&asJSON, "json", false, "machine output")
		cli.FormatFlags(root.PersistentFlags())
		called := false
		root.AddCommand(&cobra.Command{Use: "read", PreRunE: func(cmd *cobra.Command, _ []string) error { return cli.ValidateFormat(cmd) }, Run: func(_ *cobra.Command, _ []string) { called = true }})
		root.SetArgs(tt.args)
		err := root.ExecuteContext(t.Context())
		if (err != nil) != tt.fail || called == tt.fail || called && !asJSON || root.PersistentFlags().Lookup("env-file") != nil {
			t.Errorf("%v: called %v, JSON %v, err %v", tt.args, called, asJSON, err)
		}
	}
}

func TestDeviceFlagsArePairedAndValidatedBeforeRun(t *testing.T) {
	for _, tc := range []struct {
		args []string
		fail bool
	}{
		{[]string{"--exclude", "192.0.2.10-20", "query", "--select", "vendor=h3c"}, false},
		{[]string{"query", "--exclude", "192.0.2.10-300"}, true},
		{[]string{"query", "--exclude="}, true},
	} {
		root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().StringArray("select", nil, "")
		called := false
		root.AddCommand(&cobra.Command{Use: "query", RunE: func(cmd *cobra.Command, _ []string) error {
			called = true
			s, err := cli.DeviceSelector(cmd)
			if err == nil && s.Match(device.Device{Mgmt: netip.MustParseAddr("192.0.2.11"), Vendor: "h3c"}) {
				t.Fatal("excluded device selected")
			}
			return err
		}})
		cli.Configure(root)
		root.SetArgs(tc.args)
		err := root.ExecuteContext(t.Context())
		if tc.fail && (err == nil || !strings.Contains(err.Error(), "--exclude")) || !tc.fail && err != nil || called == tc.fail {
			t.Fatalf("%v: called %v, error %v", tc.args, called, err)
		}
	}
}

func TestExecutePreservesFinalResultStatus(t *testing.T) {
	var buf bytes.Buffer
	output := term.NewCommandOutput(&buf)
	root := &cobra.Command{Use: "probe", RunE: func(cmd *cobra.Command, _ []string) error {
		return cli.WriteCommandResult(cmd, []string{}, nil)
	}}
	root.SetOut(output)
	root.SetArgs([]string{})
	if _, err := cli.Execute(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	code := term.ExitError
	output.Finish(&code)
	var doc struct{ Status string }
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil || doc.Status != term.OutcomeStatus(code) {
		t.Fatalf("status %q, decode %v", doc.Status, err)
	}
}

func TestVersionAndActionContracts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args       []string
		op, status string
	}{
		{[]string{"--version", "--json"}, "app.version", "ok"},
		{[]string{"--format", "json", "--version"}, "app.version", "ok"},
		{[]string{"change", "--plan", "--invalid", "--json"}, "app.change.plan", "invalid"},
		{[]string{"change", "--plan", "--verify", "abc", "--json"}, "app.change", "invalid"},
	} {
		root := &cobra.Command{Use: "app", Version: "1.2.3", SilenceErrors: true, SilenceUsage: true}
		change := &cobra.Command{Use: "change", RunE: func(*cobra.Command, []string) error { return cli.ErrUsage }}
		change.Flags().Bool("plan", false, "")
		change.Flags().String("verify", "", "")
		change.MarkFlagsMutuallyExclusive("plan", "verify")
		root.AddCommand(change)
		cli.Configure(root)
		var buf bytes.Buffer
		w := term.NewCommandOutput(&buf)
		root.SetOut(w)
		root.SetArgs(tc.args)
		cmd, err := cli.Execute(t.Context(), root)
		cli.ConfigureFailure(w, cmd, tc.args, err)
		rc := cli.ExitCode(err)
		w.Finish(&rc)
		var doc struct {
			Operation, Status string
			Result            struct{ Version string }
		}
		if json.Unmarshal(buf.Bytes(), &doc) != nil || doc.Operation != tc.op || doc.Status != tc.status || rc != term.ExitStatus(tc.status) || rc == 0 && doc.Result.Version != "1.2.3" {
			t.Fatalf("%v: %d %s", tc.args, rc, buf.String())
		}
	}
}

func TestChangeAndSampleDiscovery(t *testing.T) {
	t.Parallel()
	root := &cobra.Command{Use: "netops"}
	change := &cobra.Command{Use: "change"}
	schedule, sample := &cobra.Command{Use: "schedule"}, &cobra.Command{Use: "sample"}
	root.AddCommand(change, schedule)
	schedule.AddCommand(sample)
	for _, verb := range []string{"plan", "run", "status"} {
		sample.AddCommand(&cobra.Command{Use: verb})
	}
	actions := []string{"plan", "show", "apply", "verify"}
	change.Flags().Bool("plan", false, "")
	for _, name := range []string{"show", "apply", "verify", "action", "confirm", "ticket"} {
		change.Flags().String(name, "", "")
	}
	change.MarkFlagsMutuallyExclusive(actions...)
	cli.DescribeChangeActions(change, []string{"action"}, []string{"confirm", "ticket"})
	if err := change.ValidateFlagGroups(); err != nil {
		t.Fatalf("discovery changed parser behavior: %v", err)
	}

	var out bytes.Buffer
	if code := cli.Discover(t.Context(), root, []string{"commands", "--json"}, &out, io.Discard); code != 0 {
		t.Fatalf("commands exited %d", code)
	}
	type option struct {
		Name, Effect        string
		Exclusive, Requires []string
		OneRequired         []string `json:"one_required"`
	}
	var doc struct {
		Result struct {
			Commands []struct {
				Path, Effect, Configuration string
				Flags                       []option
			}
		}
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	flags := map[string]option{}
	want := map[string]string{"plan": "offline_read", "run": "collect", "status": "offline_read"}
	for _, cmd := range doc.Result.Commands {
		if cmd.Path == "netops change" {
			for _, f := range cmd.Flags {
				flags[f.Name] = f
			}
		}
		if name, ok := strings.CutPrefix(cmd.Path, "netops schedule sample "); ok {
			if cmd.Effect != want[name] || cmd.Configuration != "environment" {
				t.Errorf("sample %s: got %s/%s", name, cmd.Effect, cmd.Configuration)
			}
			delete(want, name)
		}
	}
	if len(want) > 0 {
		t.Errorf("missing sampling actions: %v", want)
	}
	for name, effect := range map[string]string{"plan": "plan", "show": "read", "apply": "operator", "verify": "verify"} {
		f := flags[name]
		if f.Effect != effect || !slices.Equal(f.OneRequired, actions) || len(f.Exclusive) != 3 || slices.Contains(f.Exclusive, name) {
			t.Errorf("invalid action: %+v", f)
		}
	}
	for name, requires := range map[string][]string{"plan": {"action"}, "action": {"plan"}, "apply": {"confirm", "ticket"}, "confirm": {"apply"}, "ticket": {"apply"}} {
		if !slices.Equal(flags[name].Requires, requires) {
			t.Errorf("--%s requires %v, want %v", name, flags[name].Requires, requires)
		}
	}
}
