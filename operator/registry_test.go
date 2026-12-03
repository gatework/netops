package operator_test

import (
	"context"
	"errors"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/operator"
)

func TestCheckedRoutesAndTypedCalls(t *testing.T) {
	t.Parallel()
	root := &cobra.Command{Use: "tool"}
	root.AddCommand(&cobra.Command{Use: "check"})
	for _, route := range []operator.Route{{Path: "wrong"}, {Path: "check", Flags: "unknown"}, {Path: "check", Required: "missing"}} {
		if _, err := operator.CheckedCatalog(root, nil, []operator.Route{route}); err == nil {
			t.Fatal("invalid route registered", route)
		}
	}
	input := map[string]any{"type": "object", "additionalProperties": false}
	type row struct {
		Device    string            `json:"device"`
		Overrides map[string]string `json:"overrides"`
	}
	op := operator.Operation{ID: "tool.check", Effect: "plan+verify", InputSchema: input, OutputSchema: operator.ResultSchemaFor[row]()}
	var value any = row{Device: "ac1"}
	op.Invoke = func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"schema": "tool.check.v1", "status": "ok", "result": value, "issues": []any{}, "evidence": []any{}, "next_actions": []any{}}, nil
	}
	registry, err := operator.NewRegistry([]operator.Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	one, _ := operator.ParseGrants("plan")
	both, _ := operator.ParseGrants("plan,verify")
	if _, err := registry.Call(t.Context(), op.ID, nil, one); !errors.Is(err, operator.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := registry.Call(t.Context(), op.ID, map[string]any{"args": "x"}, both); !errors.Is(err, operator.ErrArguments) {
		t.Fatal(err)
	}
	if _, err := registry.Call(t.Context(), op.ID, nil, both); err != nil {
		t.Fatal(err)
	}
	value = map[string]any{"different": true}
	if _, err := registry.Call(t.Context(), op.ID, nil, both); !errors.Is(err, operator.ErrResult) {
		t.Fatal(err)
	}
	value = map[string]any{"device": "ac1", "overrides": map[string]any{"port": 1}}
	if _, err := registry.Call(t.Context(), op.ID, nil, both); !errors.Is(err, operator.ErrResult) {
		t.Fatal("accepted a non-string override", err)
	}
	if _, err := operator.NewRegistry([]operator.Operation{op, op}); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestResultReferences(t *testing.T) {
	t.Parallel()
	type device struct {
		Name string `json:"name"`
	}
	type edge struct {
		From device `json:"from"`
		To   device `json:"to"`
	}
	out := map[string]any{"schema": "net.path.v1", "status": "ok", "result": edge{device{"A"}, device{"B"}}, "issues": []any{}, "evidence": []any{}, "next_actions": []any{}}
	for _, schema := range []map[string]any{
		operator.ResultSchemaFor[edge](),
		operator.WithResultSchema(map[string]any{"type": "object", "$defs": map[string]any{"device": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}, "required": []string{"name"}}}, "properties": map[string]any{"from": map[string]any{"$ref": "#/$defs/device"}, "to": map[string]any{"$ref": "#/$defs/device"}}}),
	} {
		op := operator.Operation{ID: "net.path", Effect: "read", InputSchema: map[string]any{"type": "object", "additionalProperties": false}, OutputSchema: schema, Invoke: func(context.Context, map[string]any) (map[string]any, error) { return out, nil }}
		r, err := operator.NewRegistry([]operator.Operation{op})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Call(t.Context(), op.ID, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
}
