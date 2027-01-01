package patrol

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gatework/netops/v2/term"
)

type launcher struct {
	module string
	prefix []string
}

func (l launcher) forModule(module string) []string {
	if len(l.prefix) == 0 {
		return []string{module}
	}
	out := slices.Clone(l.prefix)
	if l.module == "netops" && module != "netops" {
		out = append(out, module)
	}
	return out
}

func (l launcher) show(b *strings.Builder, module string, action *NextAction) bool {
	if action == nil || len(action.Route) == 0 {
		return false
	}
	args := append(l.forModule(module), action.Route...)
	for _, key := range slices.Sorted(maps.Keys(action.Arguments)) {
		args = append(args, "--"+strings.ReplaceAll(key, "_", "-"), action.Arguments[key])
	}
	fmt.Fprintf(b, "%s  %s\n", term.SingleLine(action.Purpose), term.ShellCommand(args))
	return true
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "时间待核"
	}
	return t.UTC().Format("2006-01-02 15:04:05Z")
}

func renderCoverage(b *strings.Builder, r Report) {
	c := r.ObservationCoverage
	if c == nil {
		return
	}
	unit := term.SingleLine(c.Unit)
	if a := c.Latest; a != nil {
		fmt.Fprintf(b, "  最近采集  %s · 覆盖 %d/%d %s", stamp(a.At), a.Members, c.Selected, unit)
		if a.Failed > 0 {
			fmt.Fprintf(b, " · 失败 %d", a.Failed)
		}
		if a.ID != r.After {
			b.WriteString(" · 与本次评估不同批")
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(b, "  本次评估  %d/%d %s", c.Members, c.Selected, unit)
	if !r.Comparable {
		b.WriteString(" · 不能判断新增或恢复")
	}
	if len(r.Gaps) > 0 {
		b.WriteString(" · 不能据此判断全网健康")
	}
	b.WriteByte('\n')
	ref := c.Reference
	if ref == nil {
		return
	}
	label := "历史清单"
	if ref.ID == r.After {
		label = "同批清单"
	}
	fmt.Fprintf(b, "  %s  %s 至 %s · %d/%d %s\n            %d 台 %s（原始 %d，归并 %d）\n",
		label, stamp(ref.First), stamp(ref.Last), ref.Members, c.Selected, unit, ref.Objects, term.SingleLine(ref.Unit), ref.Observations, ref.Observations-ref.Objects)
	for _, g := range ref.Checks {
		level := map[string]string{"critical": "严重", "high": "高", "medium": "中", "low": "低", "info": "信息"}[g.Severity]
		fmt.Fprintf(b, "    历史待核实  %s  %s %d 条", level, term.SingleLine(g.Title), g.Count)
		if len(g.Gaps) > 0 {
			b.WriteString("（有采集或解析提示）")
		}
		b.WriteByte('\n')
	}
}

// A preview never enables the scheduler or requests a collection.
func (p Page) renderSchedule(b *strings.Builder, l launcher) {
	for _, r := range p.Reports {
		if r.ObservationCoverage == nil || !slices.Contains(r.Gaps, "regular_pair_unverified") {
			continue
		}
		program := "netops"
		if (l.module == "netops" || len(l.prefix) > 1) && len(l.prefix) > 0 {
			program = l.prefix[0]
		}
		args := []string{program, "schedule", "plan", "--environment", p.Environment}
		fmt.Fprintf(b, "自动比较需要两轮同范围的常规采集，手工补采不计入。用统一 CLI 预览计划  %s\n", term.ShellCommand(args))
		return
	}
}

// command renders the original selection as separate shell arguments. A
// continuation keeps even the limit and detail mode because both bind its cursor.
func (o Options) command(args []string) string {
	args = append(args, "patrol", "--environment", o.Environment)
	if o.Module != "" {
		args = append(args, "--module", o.Module)
	}
	if o.Focus != "" {
		args = append(args, "--focus", o.Focus)
	}
	if o.Region != "" {
		args = append(args, "--fabric", o.Region)
	}
	if o.Before != "" {
		args = append(args, "--before", o.Before, "--after", o.After)
	}
	if o.FailuresOnly {
		args = append(args, "--failures-only")
	} else if o.Issues {
		args = append(args, "--issues")
	}
	if o.Event != "" {
		args = append(args, "--event", o.Event)
	}
	if o.Rule != "" {
		args = append(args, "--rule", o.Rule)
	}
	if len(o.Change) > 0 {
		args = append(args, "--change", strings.Join(o.Change, ","))
	}
	if o.Changes {
		args = append(args, "--changes")
	}
	if o.Detail {
		args = append(args, "--detail")
	}
	if o.Limit > 0 {
		args = append(args, "--limit", strconv.Itoa(o.Limit))
	}
	if o.Cursor != "" {
		args = append(args, "--cursor", o.Cursor)
	}
	return term.ShellCommand(args)
}
