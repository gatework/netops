package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/term"
)

func TestEarlyMachineFailureUsesDeclaredContract(t *testing.T) {
	for _, tc := range []struct {
		name   string
		argv   []string
		exit   int
		cause  error
		cancel bool
		want   string
	}{
		{"required", []string{"--json"}, 2, cli.WithIssue(errors.New("sensitive-input"), "output", "required"), false, "invalid_arguments"},
		{"deadline", []string{"--json"}, 1, context.DeadlineExceeded, false, "timeout"},
		{"interrupt", []string{"--format", "json"}, 130, nil, true, "interrupted"},
		{"positional", []string{"--", "--json"}, 2, cli.ErrUsage, false, ""},
		{"flag_value", []string{"--label", "--json"}, 2, cli.ErrUsage, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{Use: "export"}
			cmd.Flags().String("label", "", "")
			cli.SetResultSchema(cmd, "tool.export.v2")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			cmd.SetContext(ctx)
			var buf bytes.Buffer
			out := term.NewCommandOutput(&buf)
			cli.ConfigureFailure(out, cmd, tc.argv, tc.cause)
			code := tc.exit
			out.Finish(&code)
			if code != tc.exit || strings.Contains(buf.String(), "sensitive-input") {
				t.Fatal(buf.String())
			}
			if tc.want == "" {
				if buf.Len() != 0 {
					t.Fatal(buf.String())
				}
				return
			}
			var got struct {
				Schema, Operation string
				Version           int `json:"result_version"`
				Result            json.RawMessage
				Issues            []term.Issue
			}
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil || got.Schema != term.OperationSchema || got.Operation != "tool.export" || got.Version != 2 || string(got.Result) != "null" || len(got.Issues) != 1 || got.Issues[0].Code != tc.want {
				t.Fatalf("document: %v %s", err, buf.Bytes())
			}
			if tc.name == "required" && (got.Issues[0].Field != "output" || got.Issues[0].Reason != "required") {
				t.Fatal(got.Issues)
			}
		})
	}
}

func TestStartupFormatRespectsTerminatorAndFlagValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"export", "-o", "--json"}, false},
		{[]string{"export", "--output", "--json"}, false},
		{[]string{"export", "--output=x", "--json=1"}, true},
		{[]string{"export", "--unknown", "--json=TRUE"}, true},
		{[]string{"export", "--json=1", "--json=0"}, false},
		{[]string{"export", "--", "--json"}, false},
		{[]string{"--env-file", "--json", "export"}, false},
	} {
		root := &cobra.Command{Use: "tool"}
		child := &cobra.Command{Use: "export", Run: func(*cobra.Command, []string) {}}
		child.Flags().StringP("output", "o", "", "")
		root.AddCommand(child)
		cli.Configure(root)
		if got := cli.MachineOutput(root, tc.args); got != tc.want {
			t.Errorf("%v: %t", tc.args, got)
		}
	}
}
