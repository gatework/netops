package cli

import (
	"fmt"
	"slices"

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
	applySections(root, sections, "其他命令：", true)
}

func applySections(root *cobra.Command, sections []Section, other string, strict bool) {
	commands := make(map[string]*cobra.Command)
	for _, cmd := range root.Commands() {
		if !cmd.Hidden && cmd.GroupID != "other" {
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
	for name, c := range commands {
		if strict {
			panic(fmt.Sprintf("cli: missing section for %s %s", root.Name(), name))
		}
		// Applications may inject an extra command into the root.
		c.GroupID = "other"
	}
	root.AddGroup(&cobra.Group{ID: "other", Title: other})
}

// Workflows orders root commands by operator task. Applications own the
// vocabulary of their commands. Empty sections are omitted, for instance
// a read-only app need not implement change management.
type Workflows struct {
	Query, Inspect, Collect, Evidence, Intent, Change, Settings, Modules, Tools []string
}

// Apply sets the same section order and labels in text and machine help.
// Some binaries link a subset. Unclassified extensions go under tools.
func (w Workflows) Apply(root *cobra.Command) {
	topics := []Section{
		{"network", "查询与定位：", w.Query},
		{"inspection", "检查与诊断：", w.Inspect},
		{"collection", "采集与任务：", w.Collect},
		{"evidence", "证据与历史：", w.Evidence},
		{"intent", "意图与资源：", w.Intent},
		{"change", "变更与复核：", w.Change},
		{"settings", "设置与服务：", w.Settings},
		{"domains", "业务模块：", w.Modules},
	}
	visible := make(map[string]bool)
	for _, c := range root.Commands() {
		if !c.Hidden {
			visible[c.Name()] = true
		}
	}
	var sections []Section
	for _, s := range topics {
		names := s.Commands
		s.Commands = nil
		for _, name := range names {
			if visible[name] {
				s.Commands = append(s.Commands, name)
			}
		}
		if len(s.Commands) > 0 {
			sections = append(sections, s)
		}
	}
	for _, c := range root.Commands() {
		if c.Name() == "help" || c.Name() == "completion" || c.Name() == "commands" || slices.Contains(w.Tools, c.Name()) {
			c.GroupID = "other"
		}
	}
	applySections(root, sections, "帮助与工具：", false)
}
