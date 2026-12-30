package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/cli"
)

func TestDomainHelp(t *testing.T) {
	for _, test := range []struct {
		args           []string
		wantUsageError bool
	}{
		{args: []string{}},
		{args: []string{"--help"}},
		{args: []string{"help", "inspect"}},
		{args: []string{"removed", "--help"}, wantUsageError: true},
		{args: []string{"inspect", "removed", "--help"}, wantUsageError: true},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			root := &cobra.Command{Use: "radio", Short: "定位无线终端", SilenceUsage: true, SilenceErrors: true}
			inspect := &cobra.Command{Use: "inspect", Short: "检查终端"}
			inspect.AddCommand(&cobra.Command{Use: "client", Short: "查询终端", Run: func(*cobra.Command, []string) {}})
			root.AddCommand(inspect)
			cli.ApplySections(root, cli.Section{ID: "location", Title: "定位", Commands: []string{"inspect"}})
			cli.Configure(root)
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&out)
			root.SetArgs(test.args)
			_, err := cli.Execute(t.Context(), root)
			if test.wantUsageError {
				if !errors.Is(err, cli.ErrUsage) || out.Len() != 0 {
					t.Fatalf("got %q, %v", &out, err)
				}
				return
			}
			if err != nil || !strings.Contains(out.String(), "用法：") {
				t.Fatalf("got %q, %v", &out, err)
			}
			if len(test.args) <= 1 {
				for _, text := range []string{"定位\n", "其他命令：", "  help ", "  completion ", "操作选项："} {
					if !strings.Contains(out.String(), text) {
						t.Errorf("missing %q in %s", text, &out)
					}
				}
			}
		})
	}
}

func TestJSONHelpFormats(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help", "--json"}, {"inspect", "--help", "--format", "json"}, {"help", "inspect", "--json"}} {
		root := &cobra.Command{Use: "radio"}
		root.PersistentFlags().Bool("json", false, "JSON")
		inspect := &cobra.Command{Use: "inspect", Run: func(*cobra.Command, []string) {}}
		inspect.Flags().String("format", "table", "format")
		root.AddCommand(inspect)
		cli.Configure(root)
		var out bytes.Buffer
		delivery := cli.NewDelivery(&out, &out)
		root.SetOut(delivery.Output)
		root.SetArgs(args)
		_, err := cli.Execute(t.Context(), root)
		code := cli.ExitCode(err)
		delivery.Finish(&code)
		var doc struct {
			Operation string
			Result    struct{ Command string }
		}
		if err != nil || code != 0 || json.Unmarshal(out.Bytes(), &doc) != nil || doc.Operation != "radio.help" || doc.Result.Command == "" {
			t.Fatalf("%v: %v %d %s", args, err, code, &out)
		}
	}
}

func TestLauncherHelpPreservesMachinePath(t *testing.T) {
	t.Parallel()
	root := &cobra.Command{Use: "fabric", Annotations: map[string]string{"gatework.dev/launcher": "netops"}}
	c := &cobra.Command{Use: "locate IP", Example: "  fabric locate 192.0.2.10", Run: func(*cobra.Command, []string) {}}
	root.AddCommand(c)
	var out bytes.Buffer
	if err := cli.PrintHelp(&out, c); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"netops fabric locate IP", "netops fabric locate 192.0.2.10", "netops fabric commands --json"} {
		if !strings.Contains(out.String(), s) {
			t.Fatalf("missing %q: %s", s, out.String())
		}
	}
	if cli.HelpResult(c)["command"] != "fabric locate" || c.Example != "  fabric locate 192.0.2.10" {
		t.Fatal(cli.HelpResult(c))
	}
}
