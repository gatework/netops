package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/gatework/netops/v2/term"
)

func outcomeFixture(status string) map[string]any {
	return term.OperationDocument("inner.read", "inner", map[string]any{
		"schema": "inner.read.v2", "result": nil, "status": status, "evidence": []any{map[string]any{"id": uint64(1<<63) + 1}},
		"pagination": map[string]any{"next_offset": 24}, "issues": []map[string]any{{"code": "fixture"}},
		"next_actions": []any{map[string]any{"operation": "test.read", "arguments": map[string]any{}}},
	})
}

func runnerFixture(doc map[string]any, plain bool, code int, cancelBefore, cancelAfter func()) Runner {
	return func(_ context.Context, _ []string, dst, _ io.Writer) int {
		if plain {
			dst = struct{ io.Writer }{dst}
		}
		if cancelBefore != nil {
			cancelBefore()
		}
		if doc != nil {
			if err := term.WriteOutcome(dst, doc); err != nil {
				return term.ExitError
			}
		}
		if cancelAfter != nil {
			cancelAfter()
		}
		return code
	}
}

func TestRunnerWireParity(t *testing.T) {
	t.Parallel()
	ctx := term.WithRequestID(t.Context(), "outer")
	for _, status := range term.Statuses() {
		for _, plain := range []bool{false, true} {
			doc := outcomeFixture(status)
			run := runnerFixture(doc, plain, term.ExitStatus(status), nil, nil)
			got, err := execute(ctx, run, "test.read", nil)
			a, _ := json.Marshal(got)
			b, _ := json.Marshal(term.OperationDocument("test.read", "outer", doc))
			if err != nil || !bytes.Equal(a, b) {
				t.Fatalf("%s plain=%t: %v %s want %s", status, plain, err, a, b)
			}
		}
	}
}

func TestRunnerRequiresOneCompleteKnownEnvelope(t *testing.T) {
	t.Parallel()
	for _, plain := range []bool{false, true} {
		for _, key := range []string{"result", "result_version", "operation", "request_id", "schema", "issues", "next_actions", "status", "evidence", "unknown_schema", "bad_status", "null_array"} {
			doc := outcomeFixture("ok")
			switch key {
			case "unknown_schema":
				doc["schema"] = "gatework.operation.v3"
			case "bad_status":
				doc["status"] = "pending"
			case "null_array":
				doc["issues"] = []map[string]any(nil)
			default:
				delete(doc, key)
			}
			if _, err := execute(t.Context(), runnerFixture(doc, plain, 0, nil, nil), "test.read", nil); !errors.Is(err, ErrResult) {
				t.Errorf("%s plain=%t: %v", key, plain, err)
			}
		}
		doc := outcomeFixture("ok")
		run := runnerFixture(doc, plain, 0, nil, nil)
		duplicate := func(ctx context.Context, args []string, dst, diag io.Writer) int {
			run(ctx, args, dst, diag)
			return run(ctx, args, dst, diag)
		}
		if _, err := execute(t.Context(), duplicate, "test.read", nil); !errors.Is(err, ErrResult) {
			t.Errorf("duplicate plain=%t: %v", plain, err)
		}
	}
}

func TestRunnerCancellation(t *testing.T) {
	t.Parallel()
	for _, plain := range []bool{false, true} {
		for _, stage := range []string{"empty", "completed", "uncommitted", "interrupted", "needs_review"} {
			ctx, cancel := context.WithCancel(t.Context())
			var before, after func()
			status := "ok"
			before = cancel
			switch stage {
			case "completed":
				before, after = nil, cancel
			case "interrupted", "needs_review":
				status = stage
			}
			doc := outcomeFixture(status)
			doc["result"] = map[string]any{"stored": true, "reference": "unit"}
			if stage == "empty" {
				doc = nil
			}
			got, err := execute(ctx, runnerFixture(doc, plain, term.ExitStatus(status), before, after), "test.read", nil)
			cancel()
			if stage == "empty" || stage == "uncommitted" {
				if !errors.Is(err, context.Canceled) || got != nil {
					t.Fatalf("%s plain=%t: %v %v", stage, plain, got, err)
				}
			} else if err != nil || got["status"] != status || !bytes.Contains(got["result"].(json.RawMessage), []byte("unit")) {
				t.Fatalf("%s plain=%t: %v %v", stage, plain, got, err)
			}
		}
	}
}

func TestRunnerLegacyConversion(t *testing.T) {
	t.Parallel()
	for _, plain := range []bool{false, true} {
		doc := map[string]any{"schema": "legacy.read.v4", "status": "error", "result": nil, "freshness": map[string]any{"next_action": map[string]any{"operation": "test.refresh"}}}
		got, err := execute(t.Context(), runnerFixture(doc, plain, 1, nil, nil), "test.read", nil)
		if err != nil || got["status"] != "failed" || got["result_version"] != 4 || len(got["next_actions"].([]any)) != 1 || got["freshness"] != nil {
			t.Fatalf("plain=%t: %v %v", plain, got, err)
		}
	}
}
