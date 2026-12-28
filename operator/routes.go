package operator

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// CheckedCatalog binds the declared Cobra routes at startup. A misspelled path,
// flag or required input is an error even when the CLI otherwise supports handoff.
func CheckedCatalog(root *cobra.Command, run Runner, routes []Route) ([]Operation, error) {
	ops := Catalog(root, run, routes)
	_, err := NewRegistry(ops)
	return ops, err
}

func checkRoutes(root *cobra.Command, routes []Route) error {
	var issues []error
	for _, route := range routes {
		if err := checkRoute(root, route); err != nil {
			issues = append(issues, err)
		}
	}
	return errors.Join(issues...)
}

func checkRoute(root *cobra.Command, route Route) error {
	if route.ExecutionIDOnly && (route.Path != "change" || route.Action != "verify") {
		return errors.New("operator: execution ID restriction requires change.verify")
	}
	cmd := root
	for path := range strings.SplitSeq(route.Path, ".") {
		if path == "" && route.Path == "" {
			break
		}
		i := slices.IndexFunc(cmd.Commands(), func(c *cobra.Command) bool { return c.Name() == path })
		if i < 0 {
			return fmt.Errorf("operator: unknown command %q", route.Path)
		}
		cmd = cmd.Commands()[i]
	}
	for _, fixed := range route.Fixed {
		if strings.HasPrefix(fixed, "--") && fixed != "--" {
			name, _, _ := strings.Cut(strings.TrimPrefix(fixed, "--"), "=")
			if cmd.Flag(name) == nil {
				return fmt.Errorf("operator: %s has no fixed flag %q", route.Path, name)
			}
		}
	}
	for name := range strings.FieldsSeq(route.Flags) {
		if cmd.Flag(name) == nil {
			return fmt.Errorf("operator: %s has no flag %q", route.Path, name)
		}
	}
	operands := strings.Fields(route.Operands)
	flags := strings.Fields(route.Flags)
	for name := range strings.FieldsSeq(route.Required) {
		if !slices.Contains(flags, name) && !slices.Contains(operands, name) {
			return fmt.Errorf("operator: %s requires undeclared input %q", route.Path, name)
		}
	}
	return nil
}

// BindRoute binds a single declared native command and verifies its route and flags.
func BindRoute(cmd *cobra.Command, run Runner, route Route) (Operation, error) {
	if strings.Join(strings.Fields(cmd.CommandPath())[1:], ".") != route.Path {
		return Operation{}, fmt.Errorf("operator: mismatched native route %q", route.Path)
	}
	if err := checkRoute(cmd.Root(), route); err != nil {
		return Operation{}, err
	}
	return bind(cmd, run, route), nil
}

// WithCommandRoute attaches an argv renderer to a provider operation. Keep
// the original handler, schemas, authorization and projection metadata.
func (op Operation) WithCommandRoute(cmd *cobra.Command, route Route) (Operation, error) {
	bound, err := BindRoute(cmd, nil, route)
	if err != nil {
		return Operation{}, err
	}
	op.binding = bound.binding
	op.Route = bound.Route
	return op, nil
}
