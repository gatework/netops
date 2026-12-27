package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/term"
)

type limitedBuffer struct {
	document map[string]any
	canceled func() error
	late     bool
	data     bytes.Buffer
	limit    int64
	err      error
}

func (b *limitedBuffer) WriteOutcome(doc map[string]any) error {
	if b.err != nil {
		return b.err
	}
	if b.document != nil || b.data.Len() != 0 {
		b.err = ErrResult
		return b.err
	}
	// Catalog runners historically hand these fields to providers as
	// RawMessage. Keep export verification and scoped evidence projection
	// compatible without buffering or decoding the command's stdout.
	b.document = make(map[string]any, len(doc))
	for key, value := range doc {
		switch key {
		case "next_actions", "issues", "result_version", "schema", "status", "operation", "request_id", "result", "evidence", "freshness":
			// Named scalars and typed slices have the same wire contract as
			// their builtin equivalents. Domain payloads stay opaque.
			raw, err := json.Marshal(value)
			if err != nil {
				b.err = ErrResult
				return b.err
			}
			if int64(len(raw)) > b.limit {
				b.err = failure.New(failure.CodeLimit, "operator").Because("result_budget")
				return b.err
			}
			b.limit -= int64(len(raw))
			value, err = decodeField(key, raw)
			if err != nil {
				b.err = err
				return b.err
			}
		}
		b.document[key] = value
	}
	b.late = b.canceled != nil && b.canceled() != nil
	return nil
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.document != nil {
		b.err = ErrResult
		return 0, b.err
	}
	if b.err != nil || int64(len(p)) > b.limit-int64(b.data.Len()) {
		b.err = failure.New(failure.CodeLimit, "operator").Because("result_budget")
		return 0, b.err
	}
	if len(p) != 0 {
		b.late = b.canceled != nil && b.canceled() != nil
	}
	return b.data.Write(p)
}

func execute(ctx context.Context, run Runner, id string, args []string) (map[string]any, error) {
	if run == nil {
		return nil, fmt.Errorf("%s has no runner", id)
	}
	out := limitedBuffer{limit: 32 << 20, canceled: ctx.Err}
	if b := budget.FromContext(ctx); b != nil {
		out.limit = min(out.limit, b.ResultRemaining())
	}
	code := run(ctx, args, &out, io.Discard)
	if out.err != nil {
		return nil, out.err
	}
	if out.document == nil {
		out.document = decodeOutcome(out.data.Bytes())
	}
	doc := runnerOutcome(id, term.RequestID(ctx), out.document, code)
	// A cancellation cannot retract a completed document. A late response
	// must explicitly report interruption or an uncertain execution. Durable
	// receipts are handled by the journal, never inferred from result fields.
	if err := ctx.Err(); err != nil && (doc == nil || out.late && doc["status"] != "needs_review" && doc["status"] != "interrupted") {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%s: %w", id, ErrResult)
	}
	return doc, nil
}

// Decode one entire wire document. Keep opaque domain fields byte-exact and
// preserve extension fields, including any paging and integer identifiers.
func decodeOutcome(raw []byte) map[string]any {
	var fields map[string]json.RawMessage
	if !json.RawMessage(raw).IsValid() || json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	doc := make(map[string]any, len(fields))
	for key, data := range fields {
		value, err := decodeField(key, data)
		if err != nil {
			return nil
		}
		doc[key] = value
	}
	return doc
}

func decodeField(key string, data json.RawMessage) (any, error) {
	switch key {
	case "result", "evidence", "freshness":
		return data, nil
	case "result_version":
		var version int
		if json.Unmarshal(data, &version) != nil {
			return nil, ErrResult
		}
		return version, nil
	default:
		var value any
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if dec.Decode(&value) != nil {
			return nil, ErrResult
		}
		return value, nil
	}
}

func runnerOutcome(id, request string, doc map[string]any, code int) map[string]any {
	schema, _ := doc["schema"].(string)
	if _, ok := doc["result"]; !ok || schema == "" {
		return nil
	}
	if schema != term.OperationSchema {
		adaptLegacy(doc, code)
	} else {
		// Validate before binding the caller's operation and request ID.
		op, _ := doc["operation"].(string)
		req, _ := doc["request_id"].(string)
		version, _ := doc["result_version"].(int)
		if op == "" || req == "" || version < 1 {
			return nil
		}
	}
	// Evidence is the scoped copy. Do not retain private suggestions twice.
	delete(doc, "freshness")
	out := term.OperationDocument(id, request, doc)
	status, _ := out["status"].(string)
	issues, _ := out["issues"].([]any)
	next, _ := out["next_actions"].([]any)
	if _, ok := out["evidence"]; !ok || issues == nil || next == nil || !slices.Contains(term.Statuses(), status) {
		return nil
	}
	return out
}

func adaptLegacy(doc map[string]any, code int) {
	status, _ := doc["status"].(string)
	if status == "" || status == "unreported" {
		status = term.OutcomeStatus(code)
		doc["status"] = status
	}
	issues, _ := doc["issues"].([]any)
	if issues == nil {
		issues = []any{}
	}
	if code != 0 && len(issues) == 0 {
		issues = append(issues, map[string]any{"code": status, "exit_code": code})
	}
	doc["issues"] = issues
	fresh, _ := doc["freshness"].(json.RawMessage)
	if _, ok := doc["evidence"]; !ok {
		doc["evidence"] = []any{}
		if len(fresh) > 0 && string(fresh) != "null" {
			doc["evidence"] = fresh
		}
	}
	if doc["next_actions"] == nil {
		var action struct {
			Next map[string]any `json:"next_action"`
		}
		doc["next_actions"] = []any{}
		if json.Unmarshal(fresh, &action) == nil && action.Next != nil {
			doc["next_actions"] = []any{action.Next}
		}
	}
}
