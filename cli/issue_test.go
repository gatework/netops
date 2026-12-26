package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/cli"
	"github.com/gatework/netops/term"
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
				Schema string
				Result json.RawMessage
				Issues []term.Issue
			}
			if err := json.Unmarshal(buf.Bytes(), &got); err != nil || got.Schema != "tool.export.v2" || string(got.Result) != "null" || len(got.Issues) != 1 || got.Issues[0].Code != tc.want {
				t.Fatalf("document: %v %s", err, buf.Bytes())
			}
			if tc.name == "required" && (got.Issues[0].Field != "output" || got.Issues[0].Reason != "required") {
				t.Fatal(got.Issues)
			}
		})
	}
}
