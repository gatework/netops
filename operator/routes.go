package operator

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// CheckedCatalog binds the declared Cobra routes at startup. A misspelled path,
// flag or required input is an error even when the CLI otherwise supports handoff.
func CheckedCatalog(root *cobra.Command, run Runner, routes []Route) ([]Operation, error) {
	for _, route := range routes {
		cmd := root
		for path := range strings.SplitSeq(route.Path, ".") {
			if path == "" && route.Path == "" {
				break
			}
			i := slices.IndexFunc(cmd.Commands(), func(c *cobra.Command) bool { return c.Name() == path })
			if i < 0 {
				return nil, fmt.Errorf("operator: unknown command %q", route.Path)
			}
			cmd = cmd.Commands()[i]
		}
		for name := range strings.FieldsSeq(route.Flags) {
			if cmd.Flag(name) == nil {
				return nil, fmt.Errorf("operator: %s has no flag %q", route.Path, name)
			}
		}
		operands := strings.Fields(route.Operands)
		flags := strings.Fields(route.Flags)
		for name := range strings.FieldsSeq(route.Required) {
			if !slices.Contains(flags, name) && !slices.Contains(operands, name) {
				return nil, fmt.Errorf("operator: %s requires undeclared input %q", route.Path, name)
			}
		}
	}
	ops := Catalog(root, run, routes)
	_, err := NewRegistry(ops)
	return ops, err
}
