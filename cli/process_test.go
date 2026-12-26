package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/term"
)

func TestProcessLogging(t *testing.T) {
	for _, tc := range []struct {
		level  string
		code   int
		logged bool
	}{
		{"", 0, false}, {"off", 0, false}, {"debug", 0, true}, {"warn", 0, false}, {"info", 0, true}, {"error", 1, true}, {"private-value", 2, false},
	} {
		var out bytes.Buffer
		code := runLogged(t.Context(), &out, tc.level, func(ctx context.Context) int {
			if tc.code == 2 {
				t.Fatal("invalid logging configuration executed command")
			}
			root := &cobra.Command{Use: "fabric", SilenceUsage: true, SilenceErrors: true}
			root.AddCommand(&cobra.Command{Use: "read", Run: func(*cobra.Command, []string) {}})
			root.SetArgs([]string{"read", "private-value"})
			if _, err := Execute(ctx, root); err != nil {
				t.Fatal(err)
			}
			return tc.code
		})
		if code != tc.code || strings.Contains(out.String(), "private-value") {
			t.Fatalf("level %q unexpected exit or disclosure", tc.level)
		}
		if !tc.logged {
			if code != term.ExitUsage && out.Len() != 0 {
				t.Fatal("unexpected logs")
			}
			continue
		}
		var row map[string]any
		if err := json.Unmarshal(out.Bytes(), &row); err != nil || row["operation"] != "fabric.read" || row["module"] != "fabric" || row["request_id"] == nil || row["duration_ms"] == nil || row["status"] != term.OutcomeStatus(code) {
			t.Fatal("missing completion", err, out.String())
		}
	}
}
