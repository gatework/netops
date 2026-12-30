package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const excludedInheritedFlags = "gatework.dev/exclude-inherited-flags"

// ExcludeInheritedFlags hides and rejects inherited options on cmd and its
// descendants. A local flag with the same name still belongs to its command.
// Configure checks the declaration before running any pre-run hooks.
func ExcludeInheritedFlags(cmd *cobra.Command, names ...string) {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}
	prev := strings.Fields(cmd.Annotations[excludedInheritedFlags])
	cmd.Annotations[excludedInheritedFlags] = strings.Join(append(prev, names...), " ")
}

func inheritedExclusions(cmd *cobra.Command) []string {
	var names []string
	for c := cmd; c != nil; c = c.Parent() {
		if s := c.Annotations[excludedInheritedFlags]; s != "" {
			names = append(names, strings.Fields(s)...)
		}
	}
	return names
}

func visibleInheritedFlags(cmd *cobra.Command) *pflag.FlagSet {
	all := cmd.InheritedFlags()
	excluded := inheritedExclusions(cmd)
	if len(excluded) == 0 {
		return all
	}
	// Cobra shares persistent flag pointers among siblings. Never hide a flag
	// on the parent or mutate its cached InheritedFlags set.
	visible := pflag.NewFlagSet(cmd.Name(), pflag.ContinueOnError)
	all.VisitAll(func(f *pflag.Flag) {
		if !slices.Contains(excluded, f.Name) {
			clone := *f
			visible.AddFlag(&clone)
		}
	})
	return visible
}

func validateInheritedFlags(cmd *cobra.Command) error {
	excluded := inheritedExclusions(cmd)
	if len(excluded) == 0 {
		return nil
	}
	inherited := cmd.InheritedFlags()
	for _, name := range excluded {
		if inherited.Changed(name) {
			err := fmt.Errorf("%w: %s 不支持 --%s，请查看 %s --help", ErrUsage, cmd.Name(), name, helpPath(cmd))
			return WithIssue(err, name, "unknown_field")
		}
	}
	return nil
}
