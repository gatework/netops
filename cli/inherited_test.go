package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/term"
)

func scopedTree() *cobra.Command {
	root := &cobra.Command{Use: "radio", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("live", false, "read a device")
	root.PersistentFlags().Bool("offline", false, "read local records")
	root.MarkFlagsMutuallyExclusive("live", "offline")
	inspect := &cobra.Command{Use: "inspect"}
	cli.ExcludeInheritedFlags(inspect, "live")
	cli.ExcludeInheritedFlags(inspect, "env-file")
	leaf := func(name string) *cobra.Command {
		return &cobra.Command{Use: name, Run: func(*cobra.Command, []string) {}}
	}
	custom := leaf("custom")
	custom.Flags().Bool("live", false, "local flag")
	inspect.AddCommand(leaf("list"), custom)
	root.AddCommand(inspect, leaf("read"))
	cli.SetHelpProgram(root, "./suite tools", "radio")
	cli.Configure(root)
	return root
}

func TestInheritedFlagVisibility(t *testing.T) {
	t.Parallel()
	root := scopedTree()
	discovery := cli.DiscoveryTree(root)
	for _, path := range []string{"inspect", "inspect list", "inspect custom", "read"} {
		want := path == "read" || path == "inspect custom"
		cmd, _, err := root.Find(strings.Fields(path))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := cli.PrintHelp(&out, cmd); err != nil {
			t.Fatal(err)
		}
		machine, err := json.Marshal(cli.HelpResult(cmd)["flags"])
		if err != nil {
			t.Fatal(err)
		}
		metadata, _, err := discovery.Find(strings.Fields(path))
		if err != nil || (metadata.Flag("live") != nil) != want ||
			strings.Contains(out.String(), "--live") != want || bytes.Contains(machine, []byte(`"name":"live"`)) != want ||
			strings.Contains(out.String(), "--env-file") != (path == "read") || !strings.Contains(out.String(), "--offline") {
			t.Fatalf("%s: %v %s %s", path, err, &out, machine)
		}
	}
	var out bytes.Buffer
	if code := cli.Discover(t.Context(), root, []string{"commands", "--json"}, &out, io.Discard); code != 0 {
		t.Fatalf("catalog exit code %d", code)
	}
	var doc struct {
		Result struct {
			Commands []struct {
				Path  string
				Flags json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	for _, row := range doc.Result.Commands {
		if row.Path == "radio inspect list" {
			if bytes.Contains(row.Flags, []byte(`"live"`)) || !bytes.Contains(row.Flags, []byte(`"offline"`)) {
				t.Fatal(string(row.Flags))
			}
			return
		}
	}
	t.Fatal("missing list command")
}

func TestInheritedFlagValidation(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"--live inspect list", "inspect list --live=false", "inspect custom --live", "read --live", "inspect list --env-file private"} {
		args := strings.Fields(input)
		root := scopedTree()
		root.SetArgs(args)
		ran := false
		root.PersistentPreRun = func(*cobra.Command, []string) { ran = true }
		_, err := cli.Execute(t.Context(), root)
		want := input == "read --live" || input == "inspect custom --live"
		if (err == nil) != want || ran != want || cli.ProcessOptions(scopedTree, args).Acquisition != want {
			t.Fatalf("%s: pre-run=%t, err=%v", input, ran, err)
		}
		if !want {
			issue, ok := term.IssueOf(err)
			if !errors.Is(err, cli.ErrUsage) || !ok || issue.Field == "" || issue.Reason != "unknown_field" ||
				!strings.Contains(err.Error(), "'./suite tools' radio inspect list --help") || strings.Contains(err.Error(), "private") {
				t.Fatalf("%s: err=%v issue=%+v", input, err, issue)
			}
		}
	}
}
