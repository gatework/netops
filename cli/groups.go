package cli

import (
	"slices"

	"github.com/spf13/cobra"
)

// Groups assigns domain commands to task-oriented sections of the root help.
// Other domain commands are queries. Infrastructure commands have fixed sections.
type Groups struct {
	Inspect []string
	Change  []string
	Data    []string
}

// Apply groups the registered commands before Configure adds help and completion.
func (g Groups) Apply(root *cobra.Command) {
	groups := []cobra.Group{
		{ID: "query", Title: "查询与定位："},
		{ID: "inspect", Title: "检查与分析："},
		{ID: "data", Title: "采集与数据："},
		{ID: "change", Title: "变更管理："},
		{ID: "tools", Title: "设置与工具："},
	}
	used := map[string]bool{"tools": true}
	for _, cmd := range root.Commands() {
		name := cmd.Name()
		switch {
		case name == "settings":
			cmd.GroupID = "tools"
		case name == "change" || slices.Contains(g.Change, name):
			cmd.GroupID = "change"
		case slices.Contains([]string{"cache", "snapshot", "collect", "inventory", "collection", "ledger", "watch"}, name) || slices.Contains(g.Data, name):
			cmd.GroupID = "data"
		case slices.Contains(g.Inspect, name):
			cmd.GroupID = "inspect"
		default:
			cmd.GroupID = "query"
		}
		used[cmd.GroupID] = true
	}
	for _, group := range groups {
		if used[group.ID] {
			root.AddGroup(&group)
		}
	}
}
