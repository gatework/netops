package cli_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/cli"
)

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
