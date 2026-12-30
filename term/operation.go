package term

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"strconv"
	"strings"
)

// ErrResultEncoding is raised before any bytes reach the output writer.
var ErrResultEncoding = errors.New("term: cannot encode operation result")

// ErrResultLimit rejects an oversized result before a partial JSON write.
var ErrResultLimit = errors.New("term: result limit exceeded")

// OperationSchema versions the envelope independently of each operation's result.
const OperationSchema = "gatework.operation.v2"

type requestKey struct{}

// WithRequest assigns one opaque correlation ID to an outer invocation.
func WithRequest(ctx context.Context) context.Context {
	if id, _ := ctx.Value(requestKey{}).(string); id != "" {
		return ctx
	}
	return context.WithValue(ctx, requestKey{}, rand.Text())
}

// WithRequestID carries a trusted server-generated audit identifier.
func WithRequestID(ctx context.Context, id string) context.Context {
	if id == "" {
		return WithRequest(ctx)
	}
	return context.WithValue(ctx, requestKey{}, id)
}

// RequestID returns the ID assigned at the entry point.
func RequestID(ctx context.Context) string { id, _ := ctx.Value(requestKey{}).(string); return id }

// Statuses returns the closed set of public execution outcomes.
func Statuses() []string {
	return []string{"ok", "partial", "failed", "invalid", "denied", "findings", "needs_review", "requires_operator", "interrupted"}
}

// ExitStatus maps a public outcome to its process exit code.
func ExitStatus(status string) int {
	switch status {
	case "ok":
		return ExitOK
	case "invalid":
		return ExitUsage
	case "findings":
		return ExitFindings
	case "needs_review", "requires_operator":
		return ExitUndecided
	case "interrupted":
		return ExitInterrupted
	default:
		return ExitError
	}
}

// OperationDocument adapts the provider's result version to the shared wire
// contract. Provider state (e.g. a pending approval) is orthogonal to success.
func OperationDocument(id, request string, doc map[string]any) map[string]any {
	if doc == nil {
		return nil
	}
	out := maps.Clone(doc)
	schema, _ := doc["schema"].(string)
	if schema != OperationSchema && strings.HasPrefix(schema, "gatework.operation.") {
		return nil
	}
	version := 1
	if schema == OperationSchema {
		if id == "" {
			id, _ = doc["operation"].(string)
		}
		if request == "" {
			request, _ = doc["request_id"].(string)
		}
	} else if i := strings.LastIndex(schema, ".v"); i > 0 {
		if v, err := strconv.Atoi(schema[i+2:]); err == nil && v > 0 {
			version = v
			if id == "" {
				id = schema[:i]
			}
		}
	}
	if request == "" {
		request = rand.Text()
	}
	out["schema"], out["operation"], out["request_id"] = OperationSchema, id, request
	if schema != OperationSchema {
		out["result_version"] = version
	}
	if status, ok := out["status"].(string); ok && schema != OperationSchema {
		switch status {
		case "incomplete", "unknown":
			out["status"] = "partial"
		case "error":
			out["status"] = "failed"
		case "pending", "approved", "running", "completed", "verified", "accepted":
			out["state"], out["status"] = status, "ok"
		case "unconfirmed":
			out["state"], out["status"] = status, "needs_review"
		}
	}
	return out
}

// OutcomeWriter accepts a structured result without capturing and reparsing stdout.
type OutcomeWriter interface {
	WriteOutcome(doc map[string]any) error
}

// WriteOutcome hands an operation to a linked caller, or emits one bounded JSON document.
func WriteOutcome(w io.Writer, doc map[string]any) error {
	if typed, ok := w.(OutcomeWriter); ok {
		return typed.WriteOutcome(doc)
	}
	body, err := marshalOutcome(doc)
	if err != nil {
		return errors.Join(ErrResultEncoding, err)
	}
	if len(body)+1 > 32<<20 {
		return ErrResultLimit
	}
	return writeBytes(w, append(body, '\n'))
}

// User-supplied result types can panic in MarshalJSON. Recovery is limited
// to encoding, before any byte reaches the writer. A writer failure must
// never lead to a second document on a partially written stream.
func marshalOutcome(doc map[string]any) (body []byte, err error) {
	defer func() {
		if recover() != nil {
			body, err = nil, ErrResultEncoding
		}
	}()
	return json.Marshal(doc)
}

// AssessmentStatus keeps incomplete coverage visible even when the same
// selection contains confirmed findings. The findings remain in the rows.
func AssessmentStatus(incomplete, findings, review bool) string {
	switch {
	case incomplete:
		return "partial"
	case findings:
		return "findings"
	case review:
		return "needs_review"
	default:
		return "ok"
	}
}
