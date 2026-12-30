package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gatework/netops/v2/term"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/gatework/netops/v2/budget"
)

var operationID = regexp.MustCompile(`^[a-z][a-z0-9_-]*(\.[a-z0-9][a-z0-9_-]*)+$`)

// Registry indexes one entry point's public operations and validates their wire contracts.
type Registry struct {
	ops           []Operation
	byID          map[string]int
	input, output map[string]*jsonschema.Resolved
}

// NewRegistry binds schemas and rejects duplicate IDs, invalid declarations and wire-name collisions.
func NewRegistry(ops []Operation) (*Registry, error) {
	r := &Registry{ops: slices.Clone(ops), byID: make(map[string]int, len(ops)), input: map[string]*jsonschema.Resolved{}, output: map[string]*jsonschema.Resolved{}}
	names := map[string]bool{}
	schemas := make(schemaCache)
	for i, op := range r.ops {
		if op.declarationErr != nil {
			return nil, op.declarationErr
		}
		name := strings.ReplaceAll(op.ID, ".", "_")
		if !operationID.MatchString(op.ID) || len(name) > 128 || names[name] {
			return nil, fmt.Errorf("operator: invalid or duplicate operation %q", op.ID)
		}
		names[name] = true
		if _, err := (Grants{}).Permits(op.Effect); err != nil {
			return nil, fmt.Errorf("%s: %w", op.ID, err)
		}
		if op.Effect == "operator_cli" {
			if len(op.Route) == 0 {
				return nil, fmt.Errorf("%s: missing operator CLI route", op.ID)
			}
		} else if op.Invoke == nil {
			return nil, fmt.Errorf("%s: missing handler", op.ID)
		}
		if extra, ok := op.InputSchema["additionalProperties"].(bool); !ok || extra {
			return nil, fmt.Errorf("%s: input must reject undeclared properties", op.ID)
		}
		in, err := schemas.resolve(op.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("%s input: %w", op.ID, err)
		}
		out, err := schemas.resolve(op.OutputSchema)
		if err != nil {
			return nil, fmt.Errorf("%s output: %w", op.ID, err)
		}
		r.byID[op.ID], r.input[op.ID], r.output[op.ID] = i, in, out
		r.ops[i] = cloneDescriptor(op)
	}
	return r, nil
}

// Keep resolved validators within one catalog build. Equal declaration bytes
// can share a validator, including across input and output positions.
type schemaCache map[string]*jsonschema.Resolved

func resolve(fields map[string]any) (*jsonschema.Resolved, error) {
	return schemaCache(nil).resolve(fields)
}

func (cache schemaCache) resolve(fields map[string]any) (*jsonschema.Resolved, error) {
	if fields["type"] != "object" {
		return nil, errors.New("expected object schema")
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	if resolved := cache[string(b)]; resolved != nil {
		return resolved, nil
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(b, &schema); err != nil {
		return nil, err
	}
	resolved, err := schema.Resolve(nil)
	if err == nil && cache != nil {
		cache[string(b)] = resolved
	}
	return resolved, err
}

// Operations returns independent descriptors in registration order.
func (r *Registry) Operations() []Operation {
	ops := slices.Clone(r.ops)
	for i, op := range ops {
		ops[i] = cloneDescriptor(op)
	}
	return ops
}

// Lookup returns a descriptor by its exact public operation ID.
func (r *Registry) Lookup(id string) (Operation, bool) {
	op, ok := r.lookup(id)
	return cloneDescriptor(op), ok
}

func cloneDescriptor(op Operation) Operation {
	op.Route = slices.Clone(op.Route)
	op.Aliases = slices.Clone(op.Aliases)
	op.InputSchema = cloneJSONObject(op.InputSchema)
	op.OutputSchema = cloneJSONObject(op.OutputSchema)
	return op
}

// These errors identify the failed stage without disclosing provider data.
var (
	ErrNotFound  = errors.New("operator: unknown operation")
	ErrDenied    = errors.New("operator: permission denied")
	ErrArguments = errors.New("operator: invalid arguments")
	ErrResult    = errors.New("operator: invalid result")
)

// Call applies grants, validates input, and validates the exact JSON result.
// Operator-only actions always return the reviewed handoff without running provider code.
func (r *Registry) Call(ctx context.Context, id string, args map[string]any, grants Grants) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = term.WithRequest(ctx)
	op, ok := r.lookup(id)
	if !ok {
		return nil, ErrNotFound
	}
	allowed, err := grants.Permits(op.Effect)
	if err != nil || !allowed || op.requiresSensitiveRead && !grants["sensitive_read"] {
		return nil, ErrDenied
	}
	if args == nil {
		args = map[string]any{}
	}
	if err := r.ValidateArguments(id, args); err != nil {
		return nil, err
	}
	var result map[string]any
	if op.Effect == "operator_cli" {
		result = HandoffWithArguments(op, args)
	} else {
		result, err = op.Invoke(ctx, args)
	}
	if err != nil {
		return nil, err
	}
	// A typed provider owns its operation identity. Only the request ID is
	// assigned by the caller. The CLI binding resolves aliases before this point.
	if result["schema"] == term.OperationSchema {
		properties, _ := op.OutputSchema["properties"].(map[string]any)
		identity, _ := properties["operation"].(map[string]any)
		if identity["const"] == id && result["operation"] != id {
			return nil, ErrResult
		}
	}
	result = term.OperationDocument(id, term.RequestID(ctx), result)
	if err := r.validateResult(id, result, budget.FromContext(ctx)); err != nil {
		return nil, err
	}
	return result, nil
}

// ValidateResult checks the document after a transport prepares a scoped projection.
func (r *Registry) ValidateResult(id string, doc map[string]any) error {
	return r.validateResult(id, doc, nil)
}

func (r *Registry) validateResult(id string, doc map[string]any, b *budget.Budget) error {
	schema, ok := r.output[id]
	if !ok {
		return ErrNotFound
	}
	body, err := json.Marshal(doc)
	if err != nil || doc == nil {
		return ErrResult
	}
	if b != nil {
		if err := b.ChargeResult(int64(len(body))); err != nil {
			return err
		}
	}
	if !validJSON(schema, body) {
		return ErrResult
	}
	return nil
}

// Internal callers only read descriptors. Execution and validation need
// neither a copy of the wire contracts nor a copy of provider state.
func (r *Registry) lookup(id string) (Operation, bool) {
	i, ok := r.byID[id]
	if !ok {
		return Operation{}, false
	}
	return r.ops[i], true
}

func wireValid(schema *jsonschema.Resolved, value map[string]any) bool {
	b, err := json.Marshal(value)
	if err != nil {
		return false
	}
	return validJSON(schema, b)
}

func validJSON(schema *jsonschema.Resolved, b []byte) bool {
	var document map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&document) != nil || document == nil {
		return false
	}
	_, ok := wireNumbers(document)
	return ok && schema.Validate(document) == nil
}

// jsonschema-go dispatches json.Number as a string for type checks.
// Preserve integral precision by validating native integers, never float64 IDs.
func wireNumbers(v any) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			n, ok := wireNumbers(val)
			if !ok {
				return nil, false
			}
			x[k] = n
		}
	case []any:
		for i, val := range x {
			n, ok := wireNumbers(val)
			if !ok {
				return nil, false
			}
			x[i] = n
		}
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, true
		}
		if !strings.ContainsAny(string(x), ".eE") {
			u, err := strconv.ParseUint(string(x), 10, 64)
			return u, err == nil
		}
		f, err := x.Float64()
		return f, err == nil
	}
	return v, true
}
