package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

// Section describes one task in the operator's vocabulary. Commands are the
// names registered directly below the root, in any order.
type Section struct {
	ID       string
	Title    string
	Commands []string
}

// ApplySections binds the command tree to its help sections in display order.
// An invalid declaration is a programming error, like an invalid Cobra GroupID.
func ApplySections(root *cobra.Command, sections ...Section) {
	commands := make(map[string]*cobra.Command)
	for _, cmd := range root.Commands() {
		if !cmd.Hidden {
			commands[cmd.Name()] = cmd
		}
	}
	for _, section := range sections {
		if section.ID == "" || section.ID == "other" || root.ContainsGroup(section.ID) || section.Title == "" || len(section.Commands) == 0 {
			panic(fmt.Sprintf("cli: invalid help section %q in %s", section.ID, root.Name()))
		}
		root.AddGroup(&cobra.Group{ID: section.ID, Title: section.Title})
		for _, name := range section.Commands {
			cmd := commands[name]
			if cmd == nil {
				panic(fmt.Sprintf("cli: unknown or duplicate command %s %s in section %s", root.Name(), name, section.ID))
			}
			cmd.GroupID = section.ID
			delete(commands, name)
		}
	}
	for name := range commands {
		panic(fmt.Sprintf("cli: missing section for %s %s", root.Name(), name))
	}
	root.AddGroup(&cobra.Group{ID: "other", Title: "其他命令："})
}
