package operator_test

import (
	"context"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/operator"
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
