package operator_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/operator"
)

func TestNextActionReplaysOnlyDeclaredScope(t *testing.T) {
	root := &cobra.Command{Use: "probe"}
	query := &cobra.Command{Use: "find VALUE", Run: func(*cobra.Command, []string) {}}
	query.Flags().Int("view", 0, "")
	query.Flags().Bool("live", false, "")
	root.PersistentFlags().String("environment", "", "")
	root.AddCommand(query)
	op, err := operator.BindRoute(query, nil, operator.Route{Path: "find", Effect: "collect", Action: "refresh", Operands: "value", Flags: "view", Fixed: []string{"--live"}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := operator.NextAction(op, map[string]any{"value": "domain name", "view": 17, "environment": "lab"})
	want := []string{"probe", "find", "--json", "--live", "--view=17", "--environment=lab", "--", "domain name"}
	if err != nil || !reflect.DeepEqual(doc["cli"], want) {
		t.Fatal(doc, err)
	}
	reg, err := operator.NewRegistry([]operator.Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		in            map[string]any
		field, reason string
	}{
		{map[string]any{"secret-field": "secret-value"}, "", "unknown_field"},
		{map[string]any{}, "value", "required"}, {map[string]any{"value": true}, "value", "invalid_value"},
	} {
		e := reg.ValidateArguments(op.ID, c.in)
		issue := operator.ErrorIssue(e)
		if !errors.Is(e, operator.ErrArguments) || strings.Contains(e.Error(), "secret") || issue.Field != c.field || issue.Reason != c.reason {
			t.Fatalf("%v: %#v", e, issue)
		}
		if _, e = operator.NextAction(op, c.in); !errors.Is(e, operator.ErrArguments) {
			t.Fatal(e)
		}
	}
	bad := operator.Catalog(root, nil, []operator.Route{{Path: "find", Effect: "read", Flags: "typo"}})
	if _, err = operator.NewRegistry(bad); err == nil {
		t.Fatal("ignored nonexistent declared flag")
	}
}

func TestCustomHandoffKeepsBoundEnvironmentAndQuotesInput(t *testing.T) {
	op := operator.Operation{
		ID: "probe.import", Effect: "operator_cli", Route: []string{"probe", "import", "--environment", "FILE", "--", "FILE"},
		Usage:       "probe import --environment FILE [--preview] -- FILE",
		InputSchema: map[string]any{"properties": map[string]any{"file": map[string]any{"type": "string", "x-gatework-cli-placeholder": "FILE"}}},
	}
	value := "operator's\nfile"
	doc := operator.HandoffWithArguments(op, map[string]any{"file": value})
	result, ok := doc["result"].(map[string]any)
	if !ok {
		t.Fatal(doc)
	}
	want := []string{"probe", "import", "--environment", "FILE", "--", value}
	if !reflect.DeepEqual(result["cli"], want) {
		t.Fatal(result["cli"])
	}
	usage, _ := result["usage"].(string)
	if !strings.Contains(usage, "--environment FILE") || strings.Contains(usage, "\n") || !strings.Contains(usage, "[--preview]") {
		t.Fatalf("unexpected usage %q", usage)
	}
}

func TestSelectorRoutePreservesScope(t *testing.T) {
	t.Parallel()
	values := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	op := operator.Operation{
		ID: "fixture.refresh",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"environment": map[string]any{"type": "string"}, "select": values, "exclude": values, "dimension": values, "filter": map[string]any{"type": "string"},
		}},
	}
	route := []string{"suite", "evidence", op.ID}
	bound := op.WithSelectorRoute(route...)
	route[0] = "changed"
	args := map[string]any{"environment": "lab", "select": []any{"id=a", "id=b"}, "exclude": []any{"id=b"}, "dimension": []string{"mac", "arp"}}
	got, err := bound.CommandLine(args)
	want := []string{"suite", "evidence", op.ID, "--json", "--environment=lab", "--select=id=a", "--select=id=b", "--exclude=id=b", "--dimension=mac", "--dimension=arp"}
	if err != nil || !reflect.DeepEqual(got, want) || len(op.Route) != 0 {
		t.Fatal(got, err)
	}
	args["filter"] = "unsupported"
	if _, err := bound.CommandLine(args); !errors.Is(err, operator.ErrArguments) {
		t.Fatal("unrepresentable filter must not be discarded", err)
	}
}

func TestDependentArgumentIssue(t *testing.T) {
	t.Parallel()
	query := &cobra.Command{Use: "find", Run: func(*cobra.Command, []string) {}}
	root := &cobra.Command{Use: "probe"}
	root.AddCommand(query)
	query.Flags().String("table", "", "")
	query.Flags().String("filter", "", "")
	op, err := operator.BindRoute(query, nil, operator.Route{Path: "find", Effect: "read", Flags: "table filter"})
	if err != nil {
		t.Fatal(err)
	}
	op.InputSchema["dependentSchemas"] = map[string]any{
		"filter": map[string]any{"properties": map[string]any{"table": map[string]any{"enum": []string{"items"}}}},
	}
	reg, err := operator.NewRegistry([]operator.Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"table": "items", "filter": "private"}
	if err := reg.ValidateArguments(op.ID, args); err != nil {
		t.Fatal(err)
	}
	args["table"] = "unrelated"
	err = reg.ValidateArguments(op.ID, args)
	issue := operator.ErrorIssue(err)
	if !errors.Is(err, operator.ErrArguments) || issue.Field != "filter" || issue.Reason != "constraint" ||
		strings.Contains(err.Error(), "private") {
		t.Fatal(err, issue)
	}
}

func TestDependentFieldDiagnostics(t *testing.T) {
	t.Parallel()
	type obj = map[string]any
	schema := obj{"type": "object", "additionalProperties": false,
		"properties":        obj{"name": obj{"type": "string"}, "ref": obj{"type": "string"}, "offset": obj{"type": "integer"}, "revision": obj{"type": "string"}},
		"dependentRequired": obj{"name": []string{"ref"}},
		"if":                obj{"required": []string{"offset"}, "properties": obj{"offset": obj{"minimum": 1}}},
		"then":              obj{"required": []string{"revision"}}}
	check := operator.InputValidator(schema)
	for _, tc := range []struct {
		name  string
		args  obj
		field string
	}{
		{"pair", obj{"name": "private-value"}, "ref"},
		{"continuation", obj{"offset": 1}, "revision"},
		{"initial", obj{"offset": 0}, ""},
		{"valid", obj{"offset": 3, "revision": "r", "name": "n", "ref": "ok"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := check(tc.args)
			if tc.field == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			issue := operator.ErrorIssue(err)
			if issue.Code != "invalid_arguments" || issue.Field != tc.field || issue.Reason != "required" {
				t.Fatalf("diagnostic %+v", issue)
			}
		})
	}
}
