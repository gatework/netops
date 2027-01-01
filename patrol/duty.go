package patrol

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/term"
)

func (o Options) filtered() bool {
	return o.Event != "" || o.Focus != "" || o.Rule != "" || o.FailuresOnly || o.Changes || len(o.Change) > 0 || o.Issues
}

// renderDuty prioritizes one read without discarding any actions from the
// machine document. Counts are always for the full authorized assessment.
func (p Page) renderDuty(b *strings.Builder, o Options, l launcher) {
	r := p.Reports[0]
	fmt.Fprintf(b, "无线值班 · %s · %s\n", term.SingleLine(p.Environment), p.conclusion(r))
	fmt.Fprintf(b, "本批  规则异常 %d（其中影响待核实 %d）· 待判定 %d · 已证变化 %d\n", p.Failures, p.NeedsVerification, p.Unknown, p.Changes)
	renderBreakdown(b, r, o)
	if len(p.Items) > 0 {
		fmt.Fprintf(b, "优先核对  共命中 %d 条，本页 %d 条", p.Matched, len(p.Items))
		if !r.ObservedAt.IsZero() {
			fmt.Fprintf(b, " · 最近观测 %s", stamp(r.ObservedAt))
		}
		b.WriteByte('\n')
		for _, item := range p.Items {
			fmt.Fprintf(b, "%s  %s  %s  %s", itemLabels[item.Severity], term.SingleLine(item.Subject), itemLabels[item.Change], term.SingleLine(item.Summary))
			renderAssessment(b, item.Assessment, false)
			renderEvent(b, item.Event, false)
			b.WriteByte('\n')
		}
	} else if o.Event != "" {
		b.WriteString("本次未找到该事件或关联组，不能据此确认恢复。\n")
	} else if o.filtered() && !(o.Changes || len(o.Change) > 0) {
		b.WriteString("当前筛选没有命中。统计与缺口仍覆盖完整授权范围。\n")
	} else if len(p.Items) == 0 && (o.Changes || len(o.Change) > 0) && r.Comparable {
		b.WriteString("可比较的项目中没有符合筛选的变化。\n")
	}
	renderCoverage(b, r)
	if r.ObservationCoverage == nil && len(r.Gaps) > 0 {
		b.WriteString("证据缺口  ")
		p.renderGaps(b, gapLabels())
		if !r.Comparable && (o.Changes || len(o.Change) > 0) {
			b.WriteString("缺少可比证据，不能判断新增或恢复。\n")
		}
	}
	if action := p.priorityRead(r, o); action != nil {
		b.WriteString("下一步  ")
		l.show(b, r.Module, action)
	} else if len(p.Items) > 0 {
		d := o
		d.Detail, d.Cursor = true, ""
		fmt.Fprintf(b, "下一步  %s\n", d.command(l.forModule(l.module)))
	} else if len(r.Gaps) > 0 {
		b.WriteString("下一步  核对当前环境的控制器清单与本地采集记录，再复核无线覆盖范围。\n")
	}
	if p.NextCursor != "" {
		o.Cursor = p.NextCursor
		fmt.Fprintf(b, "下一页  %s\n", o.command(l.forModule(l.module)))
	}
}

func (p Page) conclusion(r Report) string {
	switch {
	case r.Checked == 0 && len(r.Items) == 0 && p.Total == 0:
		return "未完成评估，不能判断健康"
	case slices.Contains(r.Gaps, "future_evidence"):
		return "观测时钟异常，结论待核"
	case slices.Contains(r.Gaps, "stale_evidence"):
		return "观测已过期，以下为当时的规则结果"
	case slices.Contains(r.Gaps, "partial_inventory"):
		return "仅覆盖部分控制器，需核实缺口"
	case p.Failures > p.NeedsVerification:
		return "有规则异常，优先核对影响"
	case p.NeedsVerification > 0:
		return "有待核实项，尚不能确认故障"
	case len(r.Gaps) > 0 || p.Unknown > 0:
		return "证据不足，不能判断全网健康"
	default:
		return "已评估范围未命中异常规则"
	}
}

func (p Page) priorityRead(r Report, o Options) *NextAction {
	c := r.ObservationCoverage
	if o.Focus == "ap" {
		if len(p.Items) > 0 && p.Items[0].NextAction != nil {
			return p.Items[0].NextAction
		}
		if c != nil && c.Reference != nil && len(c.Reference.Checks) > 0 {
			return c.Reference.Checks[0].NextAction
		}
	}
	if o.Focus == "redundancy" && r.NextAction != nil && (len(r.Breakdown) > 0 || c != nil && c.Reference != nil) {
		return r.NextAction
	}
	if c != nil && c.NextAction != nil {
		return c.NextAction
	}
	if r.NextAction != nil {
		return r.NextAction
	}
	if len(p.Items) > 0 {
		return p.Items[0].NextAction
	}
	if c != nil && c.Reference != nil && len(c.Reference.Checks) > 0 {
		return c.Reference.Checks[0].NextAction
	}
	return nil
}

func renderAssessment(b *strings.Builder, h *History, detail bool) {
	if h == nil {
		return
	}
	kind := map[string]string{"suspected_offline": "疑似离线", "flapping": "24 小时内反复切换", "long_idle": "长期未运行", "shared_registration": "共同登记", "needs_verification": "历史证据不足"}[h.Kind]
	fmt.Fprintf(b, " · %s", kind)
	if detail {
		fmt.Fprintf(b, "（独立样本 %d，状态变化 %d", h.Samples, h.Changes)
		if !h.First.IsZero() {
			fmt.Fprintf(b, "，%s 至 %s", stamp(h.First), stamp(h.Last))
		}
		b.WriteString("）")
	}
}

func renderBreakdown(b *strings.Builder, r Report, o Options) {
	if r.Module == "wireless" && o.Focus == "redundancy" && len(r.Breakdown) == 0 {
		b.WriteString("本批主备关系缺少完整 AP 证据，待核实。\n")
		return
	}
	if len(r.Breakdown) == 0 {
		return
	}
	b.WriteString("本批  ")
	for i, v := range r.Breakdown {
		if i > 0 {
			b.WriteString(" · ")
		}
		fmt.Fprintf(b, "%s %d", term.SingleLine(v.Title), v.Value)
	}
	b.WriteByte('\n')
	if o.Focus == "redundancy" {
		b.WriteString("单侧可见不能证明失去保护。\n")
	}
}
