package operator_test

import (
	"context"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/operator"
)

func TestBoundParametersAndEffect(t *testing.T) {
	t.Parallel()
	root := &cobra.Command{Use: "tool"}
	root.PersistentFlags().Bool("offline", false, "")
	root.PersistentFlags().String("environment", "", "")
	root.PersistentFlags().StringArray("select", nil, "")
	root.PersistentFlags().Int("limit", 0, "")
	snapshot := &cobra.Command{Use: "snapshot"}
	snapshot.AddCommand(&cobra.Command{Use: "show ID", Run: func(*cobra.Command, []string) {}})
	root.AddCommand(snapshot)
	run := func(_ context.Context, argv []string, stdout, _ io.Writer) int {
		if !slices.Contains(argv, "--offline") || !slices.Contains(argv, "--json") || !slices.Contains(argv, "--select=site=a") || argv[len(argv)-2] != "--" {
			t.Errorf("unsafe argv: %v", argv)
		}
		fmt.Fprint(stdout, `{"schema":"tool.snapshot.show.v1","result":{"value":1}}`)
		return 0
	}
	routes := []operator.Route{{Path: "snapshot.show", Effect: "read", Operands: "target", Flags: "limit"}}
	op := operator.Catalog(root, run, routes)[0]
	const id = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for name, args := range map[string]map[string]any{
		"raw args": {"args": []string{"--live"}}, "file": {"target": "./secret"}, "flag": {"target": "--live"},
		"environment traversal": {"target": id, "environment": "../lab"}, "coerced int": {"target": id, "limit": "3"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := op.Invoke(t.Context(), args); err == nil {
				t.Fatal("unsafe input accepted")
			}
		})
	}
	for range 8 {
		t.Run("concurrent read", func(t *testing.T) {
			t.Parallel()
			doc, err := op.Invoke(t.Context(), map[string]any{"target": id, "select": []any{"site=a"}})
			if err != nil || doc["status"] != "ok" {
				t.Fatalf("result %v, error %v", doc, err)
			}
		})
	}
}

func TestRebindingRevokesAccessAndExecution(t *testing.T) {
	t.Parallel()
	original := []operator.Operation{{ID: "tool.change.apply", Effect: "operator_cli"}}
	run := func(context.Context, []string, io.Writer, io.Writer) int { return 1 }
	bound := operator.DeclareAccess(original, []operator.AccessGroup{{Effect: "operator_cli", Names: "change.apply", Permission: "write", Scope: "devices"}})
	bound = operator.BindManagedChange(bound, "tool", "lab", run)
	cleared := operator.BindManagedChange(operator.DeclareAccess(bound, nil), "tool", "", nil)
	for _, ops := range [][]operator.Operation{original, cleared} {
		if p, s := ops[0].ManagedAccess(); p != "" || s != "" {
			t.Fatal("access retained")
		}
		if a, b := ops[0].ManagedChange(); a != nil || b != nil {
			t.Fatal("retained managed runner")
		}
	}
	if a, b := bound[0].ManagedChange(); a == nil || b == nil {
		t.Fatal("changed original binding")
	}
}

func TestMissingResultIsAnExecutionError(t *testing.T) {
	t.Parallel()
	for _, fn := range []operator.Runner{nil, func(context.Context, []string, io.Writer, io.Writer) int { return 1 }} {
		root := &cobra.Command{Use: "tool"}
		root.AddCommand(&cobra.Command{Use: "list", Run: func(*cobra.Command, []string) {}})
		op := operator.Catalog(root, fn, []operator.Route{{Path: "list", Effect: "read"}})[0]
		if _, err := op.Invoke(t.Context(), nil); err == nil {
			t.Error("accepted missing output")
		}
	}
}
