package patrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/term"
)

const reviewHelp = "离线复核配置、运行与业务验证，列出证据缺口和交接步骤。只读取已有记录，不发起探测或核销。"

// ReviewCommand uses the same authorized domain projection as the native patrol.
func ReviewCommand(module string, read Source, env ...bootstrap.Env) *cobra.Command {
	var layout bootstrap.Env
	if len(env) > 0 {
		layout = env[0]
	}
	return reviewCommand(module, []Provider{{module, read}}, nil, layout)
}

// ReviewOverview builds a local multi-domain review.
func ReviewOverview(sources []Provider, cases []ReviewCase) *cobra.Command {
	return reviewCommand("netops", sources, cases, bootstrap.Env{})
}

func (o reviewOptions) validReview(module string, sources []Provider, cases []ReviewCase) bool {
	if !o.valid(module) || o.Module != "" && !slices.ContainsFunc(sources, func(p Provider) bool { return p.Module == o.Module }) {
		return false
	}
	if o.Case != "" && (o.Module != "" || !slices.ContainsFunc(cases, func(c ReviewCase) bool { return c.Name == o.Case })) {
		return false
	}
	if o.SubjectKey != "" && !validKey(o.SubjectKey) {
		return false
	}
	if o.Basis != "" {
		target := module
		if target == "netops" {
			target = o.Module
		}
		if _, ok := parseBasis(target, o.Basis); !ok || o.SubjectKey == "" || o.Before == "" || o.After == "" || o.Case != "" {
			return false
		}
	}
	return true
}

// Be precise about cross-field constraints without exposing raw inputs.
func reviewConstraint(field string) error {
	return term.WithIssue(operator.ErrArguments, term.Issue{Code: "invalid_arguments", Field: field, Reason: "constraint"})
}

func (o reviewOptions) validationError(module string, sources []Provider, cases []ReviewCase) error {
	if o.validReview(module, sources, cases) {
		return nil
	}
	switch {
	case o.Case != "":
		return reviewConstraint("case")
	case o.Basis != "":
		return reviewConstraint("basis")
	case module == "netops" && o.Module == "" && o.Before != "" && o.After != "":
		return reviewConstraint("module")
	default:
		return operator.ErrArguments
	}
}

func reviewCommand(module string, sources []Provider, cases []ReviewCase, layout bootstrap.Env) *cobra.Command {
	var o reviewOptions
	c := &cobra.Command{Use: "review", Short: "复核配置、运行状态和业务恢复证据", Args: cobra.NoArgs,
		Long:    reviewHelp + "\n按规则选择同范围的常规轮次。手动复核须同时指定 --before 和 --after。业务恢复需要同目标、可追溯、仍有效的端到端验证。",
		Example: "  " + module + " review\n  " + module + " review --rule RULE --json"}
	addReviewFlags(c, module, sources, cases, &o)
	cli.SetCommandScope(c, "offline_read", "environment")
	cli.SetResultSchema(c, module+".review.v1")
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		if err := checkSelectors(cmd); err != nil {
			return err
		}
		o.Environment, _ = cmd.Flags().GetString("environment")
		if len(o.Pins) != 0 {
			if _, _, _, err := o.caseScope(cases, sources); err != nil {
				return fmt.Errorf("%w: --pin %s", cli.ErrUsage, pinHelp)
			}
		}
		if !o.validReview(module, sources, cases) || o.Limit < 1 {
			return fmt.Errorf("%w: 请核对复核范围、对象标识及固定批次", cli.ErrUsage)
		}
		p, err := review(cmd.Context(), module, sources, cases, layout, o, false)
		if errors.Is(err, operator.ErrArguments) {
			return fmt.Errorf("%w: 批次或续读标识无效，请重新查询首页", cli.ErrUsage)
		}
		if err != nil {
			return err
		}
		machine, _ := cmd.Flags().GetBool("json")
		format, _ := cmd.Flags().GetString("format")
		if machine || format == "json" {
			err = term.WriteOutcome(cmd.OutOrStdout(), p.document(cmd.Context(), module, o, false))
		} else {
			err = p.render(cmd.OutOrStdout(), module, o)
		}
		if err != nil {
			return err
		}
		if status := p.status(); status != "ok" {
			return outcome(status)
		}
		return nil
	}
	return c
}

func addReviewFlags(c *cobra.Command, module string, sources []Provider, cases []ReviewCase, o *reviewOptions) {
	f := c.Flags()
	if module == "netops" {
		var modules, names []string
		for _, p := range sources {
			modules = append(modules, p.Module)
		}
		for _, spec := range cases {
			names = append(names, spec.Name)
		}
		f.StringVar(&o.Module, "module", "", "限定业务模块，固定批次时必填")
		f.StringArrayVar(&o.Pins, "pin", nil, pinHelp)
		f.StringVar(&o.Case, "case", "", "按工单选择证据与交接步骤 "+strings.Join(names, ", "))
		cli.SetChoices(f.Lookup("case"), names...)
		cli.SetChoices(f.Lookup("module"), modules...)
		c.Long += "\n" + caseHelp + "\n" + pinHelp
		c.Example += "\n  netops review --case dns\n  netops review --module fabric --before ID1 --after ID2"
	}
	if module == "netops" || module == "fabric" {
		f.StringVar(&o.Region, "fabric", "", "限定 Fabric 区域，总览需指定 --module fabric")
	}
	f.StringVar(&o.SubjectKey, "subject-key", "", "巡检或复核返回的对象标识，仅限原身份与授权范围")
	if acceptsBasis(module) {
		f.StringVar(&o.Basis, "basis", "", basisHelp)
	}
	f.StringVar(&o.Rule, "rule", "", "规则 ID")
	f.StringVar(&o.Before, "before", "", "较早证据 ID")
	f.StringVar(&o.After, "after", "", "较晚证据 ID")
	if module == "netops" {
		for _, flag := range []string{"module", "before", "after", "fabric", "basis"} {
			c.MarkFlagsMutuallyExclusive("case", flag)
		}
		c.MarkFlagsMutuallyExclusive("pin", "subject-key")
		c.MarkFlagsMutuallyExclusive("pin", "module")
	}

	c.MarkFlagsRequiredTogether("before", "after")
	f.IntVar(&o.Limit, "limit", 10, "每页 1 到 100 项")
	f.StringVar(&o.Cursor, "cursor", "", "相同条件下上一页的续读标识")
}

func (p ReviewPage) actions(module string, o reviewOptions, bound bool) []object {
	actions, _ := p.reviewActions(module, o, bound)
	return actions
}
func (p ReviewPage) reviewActions(module string, o reviewOptions, bound bool) ([]object, []Handoff) {
	var links []Handoff
	actions := []object{}
	if o.SubjectKey != "" {
		return actions, nil
	}
	for n, i := range p.Items {
		if !i.canReplay {
			continue
		}
		links = append(links, Handoff{ItemIndex: n, ActionIndex: len(actions), Mode: "fixed"})
		actions = append(actions, i.action(module, p.Environment, bound || p.implicit))
	}
	return actions, links
}

func (p ReviewPage) document(ctx context.Context, module string, o reviewOptions, bound bool) object {
	id := module + ".review"
	issues := []object{}
	refs := []string{}
	for _, r := range p.Reports {
		for _, code := range r.Gaps {
			issue := object{"module": r.Module, "code": code}
			if code == "pinned_object_unavailable" {
				issue["guidance"] = reselectHelp
				if action := r.reselect(module, p.Environment, o, bound || p.implicit); action != nil {
					issue["manual_reselection"] = action
				}
			}
			issues = append(issues, issue)
		}
		for _, ref := range []string{r.Before, r.After} {
			if ref != "" {
				refs = append(refs, ref)
			}
		}
	}
	actions, links := p.reviewActions(module, o, bound)
	p.Handoffs = links
	return term.OperationDocument(id, term.RequestID(ctx), object{"schema": id + ".v1", "status": p.status(), "generated": time.Now().UTC(), "result": p, "evidence": refs, "issues": issues, "next_actions": actions})
}

func (p ReviewPage) render(w io.Writer, module string, o reviewOptions) error {
	var b strings.Builder
	fmt.Fprintf(&b, "值班复核 · %s · 仅当前授权范围\n", term.SingleLine(p.Environment))
	var coverage Page
	for _, r := range p.Reports {
		coverage.Reports = append(coverage.Reports, Report{Module: r.Module, Gaps: r.Gaps})
	}
	coverage.renderGaps(&b, gapLabels())
	for _, src := range p.Reports {
		if slices.Contains(src.Gaps, "review_basis_changed") {
			fmt.Fprintf(&b, "  %s 判定依据不匹配，保留待核 %s\n", src.Module, src.RequestedSubjectKey)
		} else if src.RequestedSubjectKey != "" {
			fmt.Fprintf(&b, "  %s 未核验对象 %s\n", src.Module, src.RequestedSubjectKey)
			fmt.Fprintln(&b, reselectHelp)
			if action := src.reselect(module, p.Environment, o, p.implicit); action != nil {
				fmt.Fprintf(&b, "手动重选  %s\n", reviewShell(module, action))
			}
		}
		if src.Region != "" {
			fmt.Fprintf(&b, "  %s 区域 %s\n", src.Module, term.SingleLine(src.Region))
		}
		if src.RequestedBefore != "" {
			fmt.Fprintf(&b, "  %s 前批未核验 %s\n", src.Module, term.SingleLine(src.RequestedBefore))
		}
		if src.RequestedAfter != "" {
			fmt.Fprintf(&b, "  %s 后批未核验 %s\n", src.Module, term.SingleLine(src.RequestedAfter))
		}
	}
	if p.Case != "" {
		b.WriteString("交接仅覆盖可见证据，不代表所有对象均已检查。\n")
	}
	fmt.Fprintf(&b, "当前确认异常 %d · 业务待验证 %d · 命中 %d\n", p.CurrentFailures, p.Pending, p.Matched)
	p.renderItems(&b)
	for _, s := range p.Steps {
		fmt.Fprintf(&b, "交接  %s\n", s)
	}
	if len(p.Items) == 0 {
		b.WriteString("下一步  核对范围和现有证据。没有匹配项不能证明业务恢复。\n")
	}
	if actions, links := p.reviewActions(module, o, false); len(actions) > 0 {
		fmt.Fprintf(&b, "下一步  固定原两批复核 [%d]  %s\n", links[0].ItemIndex+1, reviewShell(module, actions[0]))
	}
	if p.NextCursor != "" {
		fmt.Fprintf(&b, "原查询续读  --cursor %s\n", p.NextCursor)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// ReviewOperation requires a host-supplied scope for each source.
func ReviewOperation(sources []Provider, cases []ReviewCase) operator.Operation {
	return reviewOperation("netops", sources, cases, "")
}

func reviewOperation(module string, sources []Provider, cases []ReviewCase, bound string) operator.Operation {
	id := module + ".review"
	token := object{"type": "string", "minLength": 1, "maxLength": 160}
	props := object{"before": token, "after": token, "rule": token, "cursor": token, "subject_key": object{"type": "string", "pattern": "^[a-f0-9]{64}$"}, "limit": object{"type": "integer", "minimum": 1, "maximum": 100}}
	if acceptsBasis(module) {
		props["basis"] = object{"type": "string", "minLength": 69, "maxLength": 100, "description": basisHelp}
	}
	if bound == "" {
		props["environment"] = object{"type": "string", "pattern": bootstrap.EnvironmentNamePattern}
	}
	if module == "netops" {
		props["module"] = object{"type": "string", "pattern": "^[a-z]+$"}
		var names []string
		for _, c := range cases {
			names = append(names, c.Name)
		}
		if len(names) > 0 {
			props["pins"] = object{"type": "array", "description": pinHelp, "minItems": 1, "maxItems": 6, "items": object{"type": "string", "minLength": 1, "maxLength": 510}}
			props["case"] = object{"type": "string", "enum": names, "description": caseHelp}
		}
	}
	if module == "netops" || module == "fabric" {
		props["region"] = token
	}
	schema := object{"type": "object", "properties": props, "additionalProperties": false}
	validate := operator.InputValidator(schema)
	op := operator.Operation{ID: id, Effect: "read", Description: reviewHelp, Usage: module + " review", Route: []string{module, "review"}, InputSchema: schema, OutputSchema: operator.ResultSchemaFor[ReviewPage]()}
	if module == "netops" {
		op.Description += " " + caseHelp + " " + pinHelp
	}
	op.Invoke = func(ctx context.Context, args object) (object, error) {
		if args == nil {
			args = object{}
		}
		if err := validate(args); err != nil {
			return nil, err
		}
		var o reviewOptions
		b, err := json.Marshal(args)
		if err != nil || json.Unmarshal(b, &o) != nil {
			return nil, operator.ErrArguments
		}
		if err := o.validationError(module, sources, cases); err != nil {
			return nil, err
		}
		env, managed, err := invocationEnvironment(ctx, bound, o.Environment)
		if err != nil {
			return nil, err
		}
		o.Environment = env
		p, err := review(ctx, module, sources, cases, bootstrap.Env{}, o, true)
		if err != nil {
			return nil, err
		}
		return p.document(ctx, module, o, managed), nil
	}
	return op.WithResultVersions(1)
}

func (i ReviewItem) renderDecision(b *strings.Builder) {
	switch i.DecisionMode {
	case "current_conditions":
		b.WriteString("  按当前条件重评")
	case "matched_conditions":
		b.WriteString("  已核对原判定依据")
	}
	if i.DecisionMode != "" {
		if !i.EvaluatedAt.IsZero() {
			fmt.Fprintf(b, "  判定时刻 %s", i.EvaluatedAt.UTC().Format(time.RFC3339Nano))
		}
		b.WriteByte('\n')
	}
}

func (p ReviewPage) renderItems(b *strings.Builder) {
	labels := map[string]string{"critical": "严重", "high": "高", "medium": "中", "low": "低", "info": "信息", "pass": "通过", "fail": "异常", "difference": "差异", "unknown": "待核", "not_verified": "待验证"}
	reasons := gapLabels()
	for index, i := range p.Items {
		fmt.Fprintf(b, "\n[%d]  %s  %s  %s  %s  %s\n", index+1, i.Module, labels[i.Severity], term.SingleLine(i.Subject), term.SingleLine(i.Rule), term.SingleLine(i.Summary))
		i.renderDecision(b)
		if i.Impact > 0 && i.active() {
			fmt.Fprintf(b, "  已证影响 %d %s\n", i.Impact, term.SingleLine(i.Unit))
		}
		fmt.Fprintf(b, "  配置 %s · 运行 %s · 业务 %s\n", labels[i.Configuration.Status], labels[i.Runtime.Status], labels[i.Service.Status])
		stamp := "时间待核"
		if !i.ObservedAt.IsZero() {
			stamp = i.ObservedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(b, "  观测 %s %s  前批 %s  后批 %s  对象 %s\n", labels[i.Historical], stamp, term.SingleLine(i.Before), term.SingleLine(i.After), i.SubjectKey)
		for n, layer := range []Verdict{i.Configuration, i.Runtime, i.Service} {
			title := [...]string{"配置", "运行", "业务"}[n]
			if len(layer.Evidence) > 0 {
				fmt.Fprintf(b, "  %s证据  %s\n", title, term.SingleLine(strings.Join(layer.Evidence, ", ")))
			}
			if len(layer.Gaps) > 0 {
				gaps := slices.Clone(layer.Gaps)
				for j, code := range gaps {
					if reason := reasons[code]; reason != "" {
						gaps[j] = reason
					}
				}
				fmt.Fprintf(b, "  %s缺口  %s\n", title, term.SingleLine(strings.Join(gaps, "，")))
			}
		}
		for _, s := range i.Verify {
			fmt.Fprintf(b, "  待核验  %s\n", term.SingleLine(s))
		}
	}
}
