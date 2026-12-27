package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/gatework/netops/v2/term"
)

// BindQuery binds a read operation to a typed Go function without executing a
// command. A declared input schema may impose additional constraints (patterns,
// ranges, etc.). Otherwise it is derived from I. O defines result version 1.
// Use a richer Operation directly for partial results or follow-up actions.
func BindQuery[I, O any](op Operation, query func(context.Context, I) (O, error)) Operation {
	if op.Effect != "read" || query == nil {
		op.declarationErr = errors.New("operator: BindQuery requires a read handler")
		return op
	}
	if op.InputSchema == nil {
		op.InputSchema = wireSchema[I]()
	}
	op.OutputSchema = ResultSchemaFor[O]()
	id := op.ID
	op.Invoke = func(ctx context.Context, args map[string]any) (map[string]any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, ErrArguments
		}
		var in I
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		dec.UseNumber()
		if err := dec.Decode(&in); err != nil {
			return nil, ErrArguments
		}
		out, err := query(ctx, in)
		if err != nil {
			return nil, err
		}
		return term.OperationDocument(id, term.RequestID(ctx), map[string]any{
			"schema": id + ".v1", "generated": time.Now().UTC(), "status": "ok", "result": out,
			"evidence": []any{}, "issues": []any{}, "next_actions": []any{},
		}), nil
	}
	return op
}
