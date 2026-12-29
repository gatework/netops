package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/term"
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

type processShortWriter struct{}

func (processShortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestProcessCompletionUsesDeliveredOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status string
		mode   string
		code   int
	}{
		{"failed", "failure", 1}, {"denied", "failure", 1}, {"interrupted", "failure", 130},
		{"partial", "pending", 1}, {"needs_review", "pending", 4},
		{"requires_operator", "aggregate", 4}, {"failed", "aggregate", 1},
		{"ok", "short", 4}, {"failed", "text", 1}, {"requires_operator", "text", 4},
	} {
		var log, body bytes.Buffer
		var dst io.Writer = &body
		if tc.mode == "short" {
			dst = processShortWriter{}
		}
		code := runLogged(t.Context(), &log, "info", func(ctx context.Context) (exit int) {
			d := NewDelivery(dst, io.Discard)
			defer d.Finish(&exit)
			root := &cobra.Command{Use: "tool", SilenceUsage: true, SilenceErrors: true}
			root.SetOut(d.Output)
			root.SetArgs([]string{"read", "private-value", "--json"})
			child := &cobra.Command{Use: "read", Run: func(c *cobra.Command, _ []string) {
				emitProcessFixture(t, c, d, tc.mode, tc.status, term.RequestID(ctx))
			}}
			root.AddCommand(child)
			Configure(root)
			if _, err := Execute(ctx, root); err != nil {
				t.Fatal(err)
			}
			return term.ExitStatus(tc.status)
		})
		var record map[string]any
		if err := json.Unmarshal(log.Bytes(), &record); err != nil || code != tc.code || record["code"] != float64(code) || record["status"] != tc.status || record["operation"] != "tool.read" || record["stage"] != "finished" || record["duration_ms"] == nil || record["delivery_failed"] != (tc.mode == "short") || strings.Contains(log.String(), "private-value") {
			t.Fatalf("%+v code %d log %s", tc, code, &log)
		}
		if tc.mode == "short" || tc.mode == "text" {
			continue
		}
		var doc map[string]any
		if json.Unmarshal(body.Bytes(), &doc) != nil || doc["status"] != record["status"] || doc["request_id"] != record["request_id"] || doc["request_id"] == "" {
			t.Fatalf("%+v: log %s body %s", tc, &log, &body)
		}
	}
}

func emitProcessFixture(t *testing.T, c *cobra.Command, d *Delivery, mode, status, request string) {
	t.Helper()
	var err error
	switch mode {
	case "failure":
		issue := term.Issue{}
		if status == "denied" {
			issue.Code = "permission_denied"
		}
		d.Output.Failure("tool.read.v1", issue)
	case "aggregate":
		err = term.WriteOutcome(c.OutOrStdout(), term.OperationDocument("tool.read", request, map[string]any{"schema": "tool.read.v2", "status": status, "result": nil, "issues": []any{}, "evidence": []any{}, "next_actions": []any{}}))
	case "text":
		d.Output.ReportStatus(status)
		_, err = io.WriteString(c.OutOrStdout(), "private-value")
	default:
		if mode == "short" {
			d.Sent("private-value")
		}
		err = WriteCommandResult(c, "private-value", nil)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestStartupFailureMatchesRequestedCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args   []string
		schema string
	}{
		{[]string{"settings", "show", "--format", "json"}, "fixture.settings.show.v1"},
		{[]string{"--version", "--json"}, "fixture.version.v1"},
		{[]string{"change", "--apply", "ref", "--json"}, "fixture.change.apply.v1"},
	} {
		root := &cobra.Command{Use: "fixture"}
		root.Flags().Bool("version", false, "")
		root.PersistentFlags().Bool("json", false, "")
		root.PersistentFlags().String("format", "", "")
		settings := &cobra.Command{Use: "settings"}
		settings.AddCommand(&cobra.Command{Use: "show"})
		change := &cobra.Command{Use: "change"}
		change.Flags().String("apply", "", "")
		root.AddCommand(settings, change)
		if got := startupSchema(root, tc.args, nil); got != tc.schema {
			t.Fatalf("%v: %s", tc.args, got)
		}
	}
}

func TestStartupFailureBindsResultWithoutExecuting(t *testing.T) {
	t.Parallel()
	root := &cobra.Command{Use: "fixture"}
	find := &cobra.Command{Use: "find"}
	find.Flags().Bool("live", false, "")
	root.AddCommand(find)
	bind := func(cmd *cobra.Command) {
		if cmd == find && cmd.Flags().Changed("live") {
			SetResultSchema(cmd, "fixture.find.live.v2")
		}
	}
	if got := startupSchema(root, []string{"find", "--live"}, bind); got != "fixture.find.live.v2" {
		t.Fatal(got)
	}
}

func TestOperationLoggerUsesRequestScope(t *testing.T) {
	t.Parallel()
	if OperationLogger(t.Context()).Enabled(t.Context(), slog.LevelError) {
		t.Fatal("logging enabled without process configuration")
	}
	var out bytes.Buffer
	var id string
	code := runLogged(t.Context(), &out, "info", func(ctx context.Context) int {
		id = term.RequestID(ctx)
		OperationLogger(ctx).InfoContext(ctx, "collected")
		return term.ExitOK
	})
	if code != term.ExitOK || id == "" {
		t.Fatal("missing request identity")
	}
	dec := json.NewDecoder(&out)
	for _, msg := range []string{"collected", "operation"} {
		var row map[string]any
		if err := dec.Decode(&row); err != nil || row["msg"] != msg || row["request_id"] != id {
			t.Fatal(msg, row, err)
		}
	}
}

func TestPanicBeforeOutcomeIsCorrelatedAndPrivate(t *testing.T) {
	t.Parallel()
	for _, sent := range []bool{false, true} {
		var body, diag bytes.Buffer
		d := NewDelivery(&body, &diag)
		root := &cobra.Command{Use: "tool"}
		root.AddCommand(&cobra.Command{Use: "read", Run: func(*cobra.Command, []string) {
			if sent {
				d.Sent("attempt")
			}
			panic("private payload")
		}})
		root.SetOut(d.Output)
		root.SetArgs([]string{"read", "--json"})
		Configure(root)
		ctx := term.WithRequestID(t.Context(), "request")
		code := func() (code int) {
			defer d.Finish(&code)
			_, _ = Execute(ctx, root)
			return 0
		}()
		want, status := term.ExitError, "failed"
		if sent {
			want, status = term.ExitUndecided, "needs_review"
		}
		if code != want || strings.Contains(body.String()+diag.String(), "private") {
			t.Fatalf("unsafe panic outcome %d %s %s", code, &body, &diag)
		}
		for _, data := range [][]byte{body.Bytes(), diag.Bytes()} {
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil || doc["request_id"] != "request" || doc["operation"] != "tool.read" {
				t.Fatalf("lost panic context: %s %v", data, err)
			}
		}
		if !strings.Contains(body.String(), "internal_error") || !strings.Contains(body.String(), status) {
			t.Fatalf("outcome: %s", &body)
		}
	}
}

func TestOperationLoggerUsesOnlyProcessContext(t *testing.T) {
	t.Parallel()
	if OperationLogger(t.Context()).Enabled(t.Context(), slog.LevelError) {
		t.Fatal("linked caller should own its logging policy")
	}
	for _, level := range []string{"off", "info"} {
		var buf bytes.Buffer
		ctx := term.WithRequestID(t.Context(), "review-42")
		code := runLogged(ctx, &buf, level, func(ctx context.Context) int {
			OperationLogger(ctx).With("module", "fabric", "operation", "fabric.change.apply").InfoContext(ctx, "deployment", "stage", "switch_finished")
			recordCommand(ctx, "fabric.change.apply", nil)
			return term.ExitOK
		})
		if code != term.ExitOK || level == "off" && buf.Len() != 0 {
			t.Fatalf("level=%s code=%d logs=%s", level, code, &buf)
		}
		if level == "off" {
			continue
		}
		lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte{'\n'})
		if len(lines) != 2 {
			t.Fatalf("expected stage and completion: %s", &buf)
		}
		for i, line := range lines {
			var row map[string]any
			if json.Unmarshal(line, &row) != nil || row["operation"] != "fabric.change.apply" || row["module"] != "fabric" || row["request_id"] != "review-42" || bytes.Count(line, []byte(`"request_id"`)) != 1 || row["stage"] != []string{"switch_finished", "finished"}[i] {
				t.Fatalf("invalid correlation: %s", line)
			}
		}
	}
}

func TestParseNestedHelp(t *testing.T) {
	commands := func() *cobra.Command {
		root := &cobra.Command{Use: "netops"}
		root.PersistentFlags().String("environment", "", "")
		root.AddCommand(&cobra.Command{Use: "change", Run: func(*cobra.Command, []string) {}})
		return root
	}
	for _, args := range [][]string{{"change", "--help"}, {"change", "-h"}} {
		if !IsNestedHelp(commands, args) {
			t.Fatal(args)
		}
	}
	for _, args := range [][]string{{"change", "--environment", "--help"}, {"change", "--", "-h"}, {"change", "--help=false"}} {
		if IsNestedHelp(commands, args) {
			t.Fatal(args)
		}
	}
}

func TestCollectionPreviewEarlyResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		args   []string
		schema string
	}{
		{"preview", []string{"collect", "--dry-run"}, "fixture.collect.preview.v3"},
		{"parse stopped", []string{"collect", "--unknown", "--dry-run"}, "fixture.collect.preview.v3"},
		{"consumed", []string{"collect", "--output", "--dry-run"}, "fixture.collect.v2"},
		{"terminator", []string{"collect", "--", "--dry-run"}, "fixture.collect.v2"},
		{"explicit false", []string{"collect", "--dry-run", "--dry-run=false"}, "fixture.collect.v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := &cobra.Command{Use: "fixture"}
			cmd := &cobra.Command{Use: "collect"}
			cmd.Flags().Bool("dry-run", false, "")
			cmd.Flags().String("output", "", "")
			root.AddCommand(cmd)
			SetResultSchema(cmd, "fixture.collect.v2")
			SetPreviewSchema(cmd, "fixture.collect.preview.v3")
			if got := startupSchema(root, tc.args, nil); got != tc.schema {
				t.Fatalf("got %s want %s", got, tc.schema)
			}
		})
	}
}

func TestCatalogJSONPrefix(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--json", "--json=true", "--json=false", "--json=1", "--json=0", "--json=T", "--json=False"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()
			catalog := func(args []string) string {
				t.Helper()
				before := slices.Clone(args)
				if !DiscoveryRequest(args) {
					t.Fatalf("metadata route not recognized: %q", args)
				}
				root := &cobra.Command{Use: "example"}
				var out bytes.Buffer
				if code := Discover(t.Context(), root, args, &out, io.Discard); code != term.ExitOK || !slices.Equal(args, before) {
					t.Fatalf("Discover(%q) exited %d, args after %q", before, code, args)
				}
				if !json.Valid(out.Bytes()) {
					return out.String()
				}
				var doc struct{ Result json.RawMessage }
				if err := json.Unmarshal(out.Bytes(), &doc); err != nil || len(doc.Result) == 0 {
					t.Fatalf("missing catalog for %q", args)
				}
				return string(doc.Result)
			}
			want := catalog([]string{"commands", flag})
			if got := catalog([]string{flag, "commands"}); got == "" || got != want {
				t.Fatalf("catalog differs for prefix %s", flag)
			}
		})
	}
}

func TestCatalogJSONPrefixDoesNotConsumeOperands(t *testing.T) {
	t.Parallel()
	for _, args := range []string{
		"--settings commands", "--config commands", "-- commands", "--json -- commands", "--json=true --settings commands",
		"show commands", "--json lookup commands", "--json=invalid commands", "--format=json commands", "-json commands",
		"--json commands extra", "--json completion bash", "--json __complete", "__bam_cache_worker", "--root commands",
	} {
		t.Run(args, func(t *testing.T) {
			t.Parallel()
			if DiscoveryRequest(strings.Fields(args)) {
				t.Fatalf("unexpected metadata route %q", args)
			}
		})
	}
}
