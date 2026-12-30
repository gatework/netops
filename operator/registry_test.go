package operator_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/operator"
)

func TestSchemaOwnership(t *testing.T) {
	t.Parallel()
	name := map[string]any{"type": "string"}
	properties := map[string]any{"name": map[string]any{"$ref": "#/$defs/name"}}
	required := []string{"name"}
	schema := operator.WithResultSchema(map[string]any{
		"type": "object", "properties": properties, "required": required,
		"$defs": map[string]any{"name": name},
	})
	signature := func(value any) string {
		t.Helper()
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	want := signature(schema)
	name["type"], required[0] = "number", "unknown"
	delete(properties, "name")
	if signature(schema) != want {
		t.Errorf("WithResultSchema retained caller data: %v", schema)
	}
}

func TestRegistryOwnsOperationDescriptors(t *testing.T) {
	t.Parallel()
	op := operator.Operation{
		ID: "tool.check", Effect: "operator_cli", Route: []string{"tool", "check"}, Aliases: []string{"inspect"},
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"name"},
			"properties": map[string]any{"name": map[string]any{"type": "string"}},
		},
		OutputSchema: operator.WithResultSchema(map[string]any{"type": "object"}),
	}
	r, err := operator.NewRegistry([]operator.Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	change := func(item operator.Operation) {
		item.Route[0], item.Aliases[0] = "unexpected", "unexpected"
		required, _ := item.InputSchema["required"].([]string)
		if len(required) != 1 {
			t.Fatal("required lost its type")
		}
		required[0] = "unexpected"
		fields, _ := item.InputSchema["properties"].(map[string]any)
		delete(fields, "name")
		props, _ := item.OutputSchema["properties"].(map[string]any)
		result, _ := props["result"].(map[string]any)
		choices, _ := result["anyOf"].([]any)
		choices[0] = nil
	}
	want, err := json.Marshal(op)
	if err != nil {
		t.Fatal(err)
	}
	check := func(boundary string) operator.Operation {
		t.Helper()
		item, ok := r.Lookup(op.ID)
		got, err := json.Marshal(item)
		if !ok || err != nil || string(got) != string(want) {
			t.Errorf("%s changed the registry: %s, %v", boundary, got, err)
		}
		return item
	}
	change(op)
	change(check("registration"))
	change(r.Operations()[0])
	check("descriptor read")
	if issue := operator.ErrorIssue(r.ValidateArguments(op.ID, nil)); issue.Field != "name" || issue.Reason != "required" {
		t.Fatalf("diagnostic no longer matches validator: %v", issue)
	}
}

func TestRegistryProtectsNativeArguments(t *testing.T) {
	t.Parallel()
	root := &cobra.Command{Use: "tool"}
	check := &cobra.Command{Use: "check"}
	root.AddCommand(check)
	op, err := operator.BindRoute(check, nil, operator.Route{Path: "check", Effect: "read", Operands: "name"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := operator.NewRegistry([]operator.Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	properties, _ := op.InputSchema["properties"].(map[string]any)
	delete(properties, "name")
	item, _ := r.Lookup(op.ID)
	if _, err := item.CommandLine(map[string]any{"name": "sw1"}); err != nil {
		t.Errorf("native binding changed after registration: %v", err)
	}
}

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

func TestFreezeAddressesRequiresDeclarationAndComposesAuthorization(t *testing.T) {
	t.Parallel()
	a := netip.MustParseAddr("192.0.2.1")
	b := netip.MustParseAddr("192.0.2.2")
	op := operator.Operation{ID: "wireless.watch"}
	ctx := op.WithDeviceAuthorization(t.Context(), func(_ string, d device.Device) bool { return d.ID == "ac" })
	if _, ok := op.FreezeAddresses(ctx, []netip.Addr{a}); ok {
		t.Fatal("unreviewed route acquired a device reservation")
	}
	op = op.WithAddressSelection()
	ctx, ok := op.FreezeAddresses(ctx, []netip.Addr{a})
	if !ok {
		t.Fatal("reviewed route did not freeze its targets")
	}
	allow := operator.DeviceAuthorization(ctx)
	if !allow("wireless", device.Device{ID: "ac", Mgmt: a}) || allow("wireless", device.Device{ID: "other", Mgmt: a}) ||
		allow("wireless", device.Device{ID: "ac", Mgmt: b}) || allow("fabric", device.Device{ID: "ac", Mgmt: a}) {
		t.Fatal("frozen targets failed to preserve the provider and original authorization")
	}
}

func TestSchemaReuseRetainsDistinctConstraints(t *testing.T) {
	t.Parallel()
	route := func(id, value string) operator.Operation {
		input := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"kind": map[string]any{"type": "string", "const": value},
		}}
		return operator.Operation{ID: id, Effect: "operator_cli", Route: []string{"example"}, InputSchema: input, OutputSchema: operator.HandoffSchema()}
	}
	a, b, c := route("example.a", "one"), route("example.b", "one"), route("example.c", "two")
	registry, err := operator.NewRegistry([]operator.Operation{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []operator.Operation{a, b} {
		if _, err := registry.Call(t.Context(), op.ID, map[string]any{"kind": "one"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := registry.Call(t.Context(), c.ID, map[string]any{"kind": "one"}, nil); !errors.Is(err, operator.ErrArguments) {
		t.Fatal(err)
	}
	c.OutputSchema = map[string]any{"type": "object", "$ref": "#/$defs/missing"}
	if _, err := operator.NewRegistry([]operator.Operation{a, b, c}); err == nil {
		t.Fatal("accepted an unresolved schema at startup")
	}
}

func TestOperationResultVersionBinding(t *testing.T) {
	t.Parallel()
	doc := map[string]any{"schema": "gatework.operation.v2", "request_id": "r", "status": "ok", "result": nil, "issues": []any{}, "evidence": []any{}, "next_actions": []any{}}
	op := operator.Operation{ID: "tool.query", Effect: "read", Invoke: func(context.Context, map[string]any) (map[string]any, error) { return doc, nil }, InputSchema: map[string]any{"type": "object", "additionalProperties": false}, OutputSchema: operator.ResultSchema()}.WithResultVersions(1, 2)
	registry, err := operator.NewRegistry([]operator.Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id      string
		version int
		ok      bool
	}{{"tool.query", 1, true}, {"tool.query", 2, true}, {"other.query", 1, false}, {"tool.query", 3, false}} {
		doc["operation"] = tc.id
		doc["result_version"] = tc.version
		if _, err := registry.Call(t.Context(), op.ID, nil, nil); (err == nil) != tc.ok {
			t.Errorf("provider result %s v%d: %v", tc.id, tc.version, err)
		}
		if err := registry.ValidateResult(op.ID, doc); (err == nil) != tc.ok {
			t.Errorf("%s v%d: %v", tc.id, tc.version, err)
		}
	}
}

func TestSensitiveReadRequiresNativeGrant(t *testing.T) {
	t.Parallel()
	called := 0
	op := operator.Operation{
		ID: "sample.detail", Effect: "read",
		InputSchema:  map[string]any{"type": "object", "additionalProperties": false},
		OutputSchema: map[string]any{"type": "object"},
		Invoke: func(context.Context, map[string]any) (map[string]any, error) {
			called++
			return map[string]any{"status": "ok"}, nil
		},
	}
	protected := op.WithSensitiveRead()
	op.ID = "sample.summary"
	reg, err := operator.NewRegistry([]operator.Operation{op, protected})
	if err != nil {
		t.Fatal(err)
	}
	for _, grants := range []operator.Grants{nil, {"read": true}, {"sensitive_read": false, "collect": true}} {
		if _, err := reg.Call(t.Context(), protected.ID, nil, grants); !errors.Is(err, operator.ErrDenied) || called != 0 {
			t.Fatalf("unauthorized detail invoked %d times: %v", called, err)
		}
	}
	if _, err := reg.Call(t.Context(), op.ID, nil, nil); err != nil || called != 1 {
		t.Fatal(err, called)
	}
	if _, err := reg.Call(t.Context(), protected.ID, nil, operator.Grants{"sensitive_read": true}); err != nil || called != 2 {
		t.Fatal(err, called)
	}
}
