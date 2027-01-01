package patrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/term"
)

type outcome string

func (e outcome) Error() string        { return string(e) }
func (e outcome) ExitStatus() int      { return term.ExitStatus(string(e)) }
func (e outcome) ResultStatus() string { return string(e) }

// ExitCode recognizes an already rendered result for native CLI runners.
func ExitCode(err error) (int, bool) {
	if status, ok := errors.AsType[outcome](err); ok {
		return status.ExitStatus(), true
	}
	return 0, false
}

type object = map[string]any

// An explicitly empty selector must never turn a fixed query into a default one.
func checkSelectors(cmd *cobra.Command) error {
	f := cmd.Flags()
	for _, name := range []string{"environment", "module", "case", "focus", "event", "fabric", "before", "after", "rule", "cursor", "subject-key", "basis"} {
		if flag := f.Lookup(name); flag != nil && flag.Changed && strings.TrimSpace(flag.Value.String()) == "" {
			return fmt.Errorf("%w: --%s 不能为空，请提供有效值或省略此参数", cli.ErrUsage, name)
		}
	}
	if f.Changed("change") {
		values, _ := f.GetStringSlice("change")
		if len(values) == 0 {
			return fmt.Errorf("%w: --change 不能为空", cli.ErrUsage)
		}
	}
	return nil
}

func description(module string) string {
	return map[string]string{
		"netops":   "日常巡检总览，离线汇总授权域的证据中断、重大变化和优先处理项",
		"fabric":   "离线巡检 Fabric 邻接、网关和风险变化，按区域追查异常",
		"baseline": "离线巡检合规偏差、整改变化和检查覆盖",
		"swtele":   "离线巡检交换机、端口劣化和资源风险变化",
		"wireless": "离线巡检控制器、AP、无线服务和射频风险变化",
		"bam":      "离线巡检关注域名的 DNS 记录、视图与查询证据",
		"firemon":  "离线巡检防火墙配置健康、HA 覆盖和关键访问流",
	}[module]
}

// Command is the standalone route, also embedded under netops.
func Command(module string, read Source, env ...bootstrap.Env) *cobra.Command {
	var layout bootstrap.Env
	if len(env) > 0 {
		layout = env[0]
	}
	return ModuleCommand(module, read, layout, module)
}

// ModuleCommand preserves the actual executable and optional suite subcommand
// as separate shell words in replay suggestions.
func ModuleCommand(module string, read Source, layout bootstrap.Env, prefix ...string) *cobra.Command {
	return command(module, []Provider{{module, read}}, layout, prefix...)
}

// Overview is the interactive aggregate route.
func Overview(sources []Provider) *cobra.Command {
	return command("netops", sources, bootstrap.Env{}, os.Args[0])
}

var wirelessTopics = []string{"ap", "redundancy"}

func command(module string, sources []Provider, layout bootstrap.Env, prefix ...string) *cobra.Command {
	var o Options
	c := &cobra.Command{Use: "patrol", Short: description(module), Args: cobra.NoArgs,
		Long:    description(module) + "。优先看证据中断，再看确认异常与变化。只读本地记录，不连接设备、不核销。\n自动比较同范围常规巡检，缺少两轮依据时显示最近观测及缺口。固定复查须同时给出 --before 和 --after。\n异常和有证据的待核项可用 review 固定原两批复核。--json 每页最多列出 10 条固定复核，另有更新时可单独核对首个对象的最新观测。",
		Example: "  " + module + " patrol\n  " + module + " patrol --changes --json\n  " + module + " patrol --failures-only --detail"}
	f := c.Flags()
	if module == "netops" {
		f.StringVar(&o.Module, "module", "", "限定业务模块，固定两批时必须指定")
		var choices []string
		for _, p := range sources {
			choices = append(choices, p.Module)
		}
		_ = c.RegisterFlagCompletionFunc("module", cobra.FixedCompletions(choices, cobra.ShellCompDirectiveNoFileComp))
	}
	addWirelessFlags(c, module, &o)
	if module == "fabric" || module == "netops" {
		f.StringVar(&o.Region, "fabric", "", "限定 Fabric 区域，总览需同时指定 --module fabric")
	}
	f.StringVar(&o.Before, "before", "", "较早的采集、台账或快照 ID")
	f.StringVar(&o.After, "after", "", "较晚的同类 ID")
	f.BoolVar(&o.Issues, "issues", false, "显示异常、差异和缺证")
	f.BoolVar(&o.Changes, "changes", false, "仅新增、恶化、改善、复核通过，排除持续与待核")
	f.StringSliceVar(&o.Change, "change", nil, "限定变化类型，可用逗号分隔。持续异常用 persistent，新增和恶化用 new,worse")
	f.StringVar(&o.Rule, "rule", "", "按巡检行中的规则 ID 精确筛选")
	cli.SetChoices(f.Lookup("change"), changeTypes...)
	c.MarkFlagsMutuallyExclusive("changes", "change")
	addExamples(c, module)
	f.BoolVar(&o.FailuresOnly, "failures-only", false, "只列命中异常规则的对象，含影响待核实项")
	f.BoolVar(&o.Detail, "detail", false, "附上来源和证据引用，默认每页 50 项")
	addPageFlags(c, module, &o)
	c.MarkFlagsMutuallyExclusive("issues", "failures-only")
	c.MarkFlagsRequiredTogether("before", "after")
	cli.SetCommandScope(c, "offline_read", "environment")
	cli.SetResultSchema(c, fmt.Sprintf("%s.patrol.v%d", module, patrolVersion(module)))
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		if err := checkSelectors(cmd); err != nil {
			return err
		}
		jsonOutput := resolveOutput(cmd, module, &o)
		if !o.validFocus(module) {
			return fmt.Errorf("%w: --focus 可选 ap 或 redundancy，总览需同时指定 --module wireless", cli.ErrUsage)
		}
		if o.Limit < 1 || o.Limit > 100 || !o.valid(module) || o.Module != "" && !slices.ContainsFunc(sources, func(p Provider) bool { return p.Module == o.Module }) {
			return fmt.Errorf("%w: 请核对模块、范围、批次和分页参数", cli.ErrUsage)
		}
		p, err := run(cmd.Context(), module, sources, layout, o, runMode{handoff: true})
		if errors.Is(err, operator.ErrArguments) {
			return fmt.Errorf("%w: 批次、范围或续读标识无效，请重新查询首页", cli.ErrUsage)
		}
		if err != nil {
			return err
		}
		if jsonOutput {
			err = term.WriteOutcome(cmd.OutOrStdout(), p.document(cmd.Context(), module, false))
		} else {
			err = p.render(cmd.OutOrStdout(), o, launcher{module, prefix})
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

func addPageFlags(c *cobra.Command, module string, o *Options) {
	f := c.Flags()
	f.BoolVar(&o.Detail, "details", false, "同 --detail")
	_ = f.MarkHidden("details")
	limitHint := "每页 1 到 100 项，默认 10 项"
	if module == "wireless" || module == "netops" {
		limitHint += "，无线简版默认 3 项"
	}
	f.IntVar(&o.Limit, "limit", 0, limitHint)
	f.StringVar(&o.Cursor, "cursor", "", "同范围上一页的续读标识")
}

func addWirelessFlags(c *cobra.Command, module string, o *Options) {
	f := c.Flags()
	if module == "wireless" || module == "netops" {
		f.StringVar(&o.Event, "event", "", "按无线事件或关联组引用复查，未命中不表示已恢复")
		f.StringVar(&o.Focus, "focus", "", "ap 查看 AP 与射频，redundancy 查看主备。总览需指定 --module wireless")
		cli.SetChoices(f.Lookup("focus"), wirelessTopics...)
		_ = c.RegisterFlagCompletionFunc("focus", cobra.FixedCompletions(wirelessTopics, cobra.ShellCompDirectiveNoFileComp))
		prefix := "  wireless patrol"
		if module == "netops" {
			prefix = "  netops patrol --module wireless"
		}
		c.Example += "\n" + prefix + " --focus ap\n" + prefix + " --focus redundancy"
	}
}

func resolveOutput(cmd *cobra.Command, module string, o *Options) bool {
	f := cmd.Flags()
	o.Environment, _ = f.GetString("environment")
	if verbose, _ := f.GetBool("verbose"); verbose && (module == "wireless" || o.Module == "wireless") {
		o.Detail = true
	}
	machine, _ := f.GetBool("json")
	format, _ := f.GetString("format")
	jsonOutput := machine || format == "json"
	if !f.Changed("limit") {
		switch {
		case o.Detail:
			o.Limit = 50
		case !jsonOutput && (module == "wireless" || o.Module == "wireless"):
			o.Limit = 3
		default:
			o.Limit = 10
		}
	}
	return jsonOutput
}

func addExamples(c *cobra.Command, module string) {
	if module == "bam" {
		c.Long += "\n关注清单偏移用 --failures-only。普通 DNS 查询只展示最近观测，需固定两份快照才能比较。"
	}
	if module == "baseline" {
		c.Example += "\n  baseline patrol --change persistent --failures-only"
	}
	if module == "netops" {
		c.Example += "\n  netops patrol --change new,worse,resolved --json\n  netops patrol --module fabric --fabric west --issues"
	}
}

func gapLabels() map[string]string {
	labels := map[string]string{
		"uplink_join_budget":              "待查 AP 超出单次上联联查范围，本轮未归并上联，请按 AP 逐一定位",
		"masked_policy":                   "标准参数已遮蔽，不能比较历史变化",
		"missing_policy":                  "缺少可核对的策略依据",
		"missing_freshness":               "缺少有效的观测时间或时效要求",
		"future_evidence":                 "观测时间晚于巡检时间",
		"missing_observation":             "缺少观测引用",
		"no_applicable_checks":            "没有可用于判定合规的检查项",
		"object_unobserved":               "缺少前后两次的同对象观测",
		"duplicate_outcome":               "同一对象存在重复判定",
		"not_assessed":                    "未完成评估",
		"regular_pair_unverified":         "没有两份可核验的常规巡检回执，变化待核",
		"source_unavailable":              "无法核验来源",
		"comparison_unavailable":          "缺少可比数据",
		"no_observations":                 "缺少观测",
		"round_interrupted":               "中间巡检未完整更新",
		"last_round_incomplete":           "最近一次巡检未完成",
		"invalid_receipt":                 "巡检回执不可核验",
		"scope_changed":                   "巡检范围已改变",
		"latest_attempt_failed":           "最近一次查询失败",
		"latest_attempt_incomplete":       "最近查询尚未确认",
		"policy_scope_ambiguous":          "策略身份或范围不唯一",
		"rule_semantics_changed":          "同一规则的判断条件已改变",
		"conflicting_observations":        "同一时刻的观测互相矛盾",
		"newer_round_unmatched":           "较新批次覆盖相关维度，未能核对同一对象，请复核新旧批次",
		"invalid_skip_receipt":            "跳过记录不可核验",
		"no_pair_fast":                    "快速指标缺少可比的两轮",
		"no_pair_runtime":                 "运行态缺少可比的两轮",
		"no_pair_running_config":          "配置缺少可比的两轮",
		"latest_attempt_unknown":          "上次尝试状态未知",
		"targets_not_configured":          "未设关注清单",
		"dns_not_observed":                "尚无本地 DNS 观测",
		"bam_settings_missing":            "BAM 设置缺失",
		"snapshot_unavailable":            "快照不可用",
		"query_history_incomplete":        "同查询历史不足",
		"import_time_only":                "仅知导入时间",
		"observation_unverified":          "观测时钟未核实",
		"configuration_stale":             "配置已过期",
		"firewall_coverage_incomplete":    "防火墙证据覆盖不全",
		"prior_snapshot_unavailable":      "前批快照不可用",
		"firewall_scope_or_clock_changed": "防火墙范围或时钟不可比",
		"round_unavailable":               "回执对应的证据已不可用",
		"collection_unavailable":          "缺少可核验的采集批次",
		"policy_unavailable":              "评估策略不可用",
		"assessment_basis_changed":        "前后评估来源不同",
		"member_unassessed":               "部分设备无法评估",
		"object_incomparable":             "有对象未评估或不可比",
		"collection_incomplete":           "采集不完整",
		"incomplete_collection":           "采集不完整",
		"stale_evidence":                  "观测已过期",
		"ledger_unavailable":              "缺少可核验的台账",
		"invalid_evidence_time":           "证据时钟异常",
		"not_newer":                       "观测时间没有推进",
		"policy_changed":                  "策略已改变",
		"latest_incomplete":               "最新采集不完整",
		"partial_inventory":               "清单覆盖不完整",
		"observation_unavailable":         "没有可核验的本地观测",
		"assessment_source_changed":       "前后评估来源不同",
		"assessment_unavailable":          "缺少可核验的评估",
		"incomplete_assessment":           "评估不完整",
		"before_assessment_unavailable":   "前批评估缺失",
		"complete_region_required":        "区域证据覆盖不完整",
		"incomplete_fast":                 "快速指标轮次未完整更新",
		"incomplete_runtime":              "运行态轮次未完整更新",
		"incomplete_running_config":       "配置轮次未完整更新",
		"inventory_unavailable":           "本地清单不可用",
		"identity_key_unavailable":        "未设置身份密钥，无法跨进程引用证据",
		"risk_evidence_incomplete":        "部分风险缺少可比证据",
		"network_evidence_incomplete":     "部分邻接或网关缺证",
		"previous_collection_unavailable": "上批采集不可用",
		"previous_collection_incomplete":  "上批采集不完整",
		"batch_not_newer":                 "批次顺序未推进",
		"device_scope_changed":            "设备范围已变化",
		"runtime_clock_skew":              "运行时钟偏差",
		"dimension_missing":               "缺少采集维度",
	}
	addReviewLabels(labels)
	return labels
}

func addReviewLabels(labels map[string]string) {
	maps.Copy(labels, map[string]string{
		"review_basis_changed":         "判定依据或作用范围已变化，无法复盘。核对关注清单、证据和原始判定时刻后另行重评",
		"ambiguous_object":             "同一批次存在多个匹配对象，停止复核",
		"pinned_object_unavailable":    "原对象不可核验，未切换至最新观测",
		"before_not_verified":          "未核验前批",
		"after_not_verified":           "未核验后批",
		"no_matching_observation":      "缺少同一对象的观测",
		"end_to_end_evidence_required": "缺少同目标的有效端到端结果",
		"missing_reference":            "缺少可追溯的引用",
		"insufficient_evidence":        "证据不足",
		"missing_sample":               "缺少本次实采样本",
		"missing_proof":                "缺少核验依据",
		"missing_baseline":             "缺少前驱计数器样本",
		"counter_reset":                "计数器已重置",
		"counter_ratio_unavailable":    "缺少计算比率的总包数",
		"query_not_covered":            "所选批次未覆盖该查询",
		"dns_evidence_incomplete":      "DNS 证据不完整",
		"intent_changed":               "配置意图已变化",
		"generation_changed":           "证据文件已更换",
		"assessment_source_changed":    "评估来源已变化",
		"ledger_receipt_mismatch":      "台账与采集回执不一致",
	})
	for class, title := range map[string]string{"fast": "快速指标", "runtime": "运行态", "running_config": "配置"} {
		for reason, label := range map[string]string{"backoff": "失败退避", "publication_timeout": "等待发布超时", "publication_cancelled": "等待发布已取消", "policy_changed": "策略变化", "history_error": "回执读取失败"} {
			labels["skipped_"+class+"_"+reason] = title + "已跳过（" + label + "）"
		}
	}
}

func (p Page) renderGaps(b *strings.Builder, reasons map[string]string) int {
	gapped := 0
	for _, r := range p.Reports {
		if len(r.Gaps) > 0 {
			gapped++
			var gaps []string
			for _, v := range r.Gaps[:min(len(r.Gaps), 5)] {
				if label := reasons[v]; label != "" {
					v = label
				}
				gaps = append(gaps, term.SingleLine(v))
			}
			fmt.Fprintf(b, "待核  %-9s %s", r.Module, strings.Join(gaps, "，"))
			if len(r.Gaps) > 5 {
				fmt.Fprintf(b, " 等 %d 项", len(r.Gaps))
			}
			b.WriteByte('\n')
		}
	}
	return gapped
}

var itemLabels = map[string]string{"critical": "严重", "high": "高", "medium": "中", "low": "低", "info": "信息", "new": "新增", "persistent": "持续", "worse": "恶化", "improved": "改善", "resolved": "复核通过", "unchanged": "未变化", "incomparable": "变化待核", "fail": "规则命中", "unknown": "待核", "difference": "差异", "pass": "通过"}

func (p Page) render(w io.Writer, o Options, launch launcher) error {
	var b strings.Builder
	p, _ = p.bindActions(false)
	o.Environment = p.Environment
	if !o.Detail && len(p.Reports) == 1 && p.Reports[0].Module == "wireless" {
		p.renderDuty(&b, o, launch)
		p.renderFollowUp(&b, launch)
		_, err := io.WriteString(w, b.String())
		return err
	}
	fmt.Fprintf(&b, "日常巡检 · %s · 仅当前授权范围\n", p.Environment)
	reasons := gapLabels()
	gapped := p.renderGaps(&b, reasons)
	fmt.Fprintf(&b, "证据缺口 %d 个模块 · 规则异常 %d（其中影响待核实 %d）· 差异 %d · 证据不足 %d · 已证变化 %d · 筛选命中 %d\n", gapped, p.Failures, p.NeedsVerification, p.Differences, p.Unknown, p.Changes, p.Matched)
	for _, r := range p.Reports {
		fmt.Fprintf(&b, "%-10s 检查 %d 项", r.Module, r.Checked)
		if !r.ObservedAt.IsZero() {
			fmt.Fprintf(&b, "  观测 %s", r.ObservedAt.UTC().Format("2006-01-02 15:04Z"))
		}
		if r.Selection != "" && (o.Detail || r.Module != "wireless") {
			fmt.Fprintf(&b, "  %s", term.SingleLine(r.Selection))
		}
		if len(r.CheckCounts) > 0 {
			fmt.Fprintf(&b, "  已豁免 %d  策略停用 %d  不适用 %d  不支持 %d", r.CheckCounts["waived"],
				r.CheckCounts["disabled"], r.CheckCounts["not_applicable"], r.CheckCounts["unsupported"])
		}
		if o.Detail || r.After != "" {
			ids := r.After
			if r.Before != "" {
				ids = r.Before + " → " + ids
			}
			source := r.Source
			switch source {
			case "frozen_evaluation":
				source = "原评估"
			case "current_policy_replay":
				source = "按当前策略重算"
			}
			fmt.Fprintf(&b, "  %s  %s", term.SingleLine(source), term.SingleLine(ids))
		}
		b.WriteByte('\n')
		renderCoverage(&b, r)
		renderBreakdown(&b, r, o)
	}
	p.renderEmpty(&b, o)
	p.renderItems(&b, o, reasons, launch)
	if len(p.Items) == 0 && gapped > 0 {
		b.WriteString("下一步  先核对巡检范围和本地采集记录，证据不足时不能判定正常。\n")
	}
	p.renderNextAction(&b, o, launch)
	p.renderSchedule(&b, launch)
	p.renderFollowUp(&b, launch)
	if p.NextCursor != "" {
		o.Cursor = p.NextCursor
		fmt.Fprintf(&b, "下一页  %s\n", o.command(launch.forModule(launch.module)))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func (p Page) renderItems(b *strings.Builder, o Options, reasons map[string]string, launch launcher) {
	for index, item := range p.Items {
		fmt.Fprintf(b, "[%d]  %s  %s  %s  %s  %s  %s  %s  %s", index+1, itemLabels[item.Severity], item.Module, term.SingleLine(item.Region), term.SingleLine(item.Subject), term.SingleLine(item.Rule), itemLabels[item.Status], itemLabels[item.Change], term.SingleLine(item.Summary))
		renderAssessment(b, item.Assessment, o.Detail)
		if item.DecisionMode == "current_conditions" {
			b.WriteString("  按当前条件重评")
		}
		renderEvent(b, item.Event, o.Detail)
		if o.Detail && item.CheckStatus != "" {
			if reason := reasons[item.Reason]; reason != "" {
				fmt.Fprintf(b, "  %s", reason)
			}
		}
		if item.Impact > 0 {
			fmt.Fprintf(b, "  涉及 %d %s", item.Impact, term.SingleLine(item.Unit))
		}
		if o.Detail && len(item.Evidence) > 0 {
			fmt.Fprintf(b, "  证据 %s", term.SingleLine(strings.Join(item.Evidence, ",")))
		}
		b.WriteByte('\n')
		if o.Detail {
			launch.show(b, item.Module, item.NextAction)
		}
	}
}

func (p Page) renderNextAction(b *strings.Builder, o Options, launch launcher) {
	for index, item := range p.Items {
		if _, ok := p.inspection(item); ok {
			p.renderInspection(b, item, index+1)
			if !o.Detail {
				break
			}
		}
	}
	for _, r := range p.Reports {
		launch.show(b, r.Module, r.NextAction)
		if r.ObservationCoverage != nil {
			launch.show(b, r.Module, r.ObservationCoverage.NextAction)
		}
		if r.ObservationCoverage != nil && r.ObservationCoverage.Reference != nil {
			for _, g := range r.ObservationCoverage.Reference.Checks {
				launch.show(b, r.Module, g.NextAction)
			}
		}
	}
	if len(p.Items) > 0 && !o.Detail && launch.show(b, p.Items[0].Module, p.Items[0].NextAction) {
		return
	}
	if len(p.Items) > 0 && !o.Detail {
		i := p.Items[0]
		if i.reviewKey != "" {
			return
		}
		o.Detail, o.Module, o.Cursor, o.Limit = true, "", "", 0
		if r, ok := p.sourceReport(i.Module); ok && r.Before != "" && r.After != "" {
			o.Before, o.After = r.Before, r.After
		} else if o.Before == "" && (i.Module == "baseline" || i.PatrolRef != "") {
			return
		}
		if i.Module == "fabric" && i.Region != "" {
			o.Region = i.Region
		}
		fmt.Fprintf(b, "下一步  %s\n", o.command(launch.forModule(i.Module)))
	}
}

func (p Page) renderFollowUp(b *strings.Builder, launch launcher) {
	module := launch.module
	for _, r := range p.Reports {
		for _, round := range r.newer {
			fmt.Fprintf(b, "提示  %s 有更新回执（%s），本次比较范围未变，需另核同一对象的当前状态。\n", term.SingleLine(round.Job), round.Finished.UTC().Format("2006-01-02 15:04Z"))
		}
	}
	if fixed, latest, links := p.reviewLinks(module, false); len(fixed) > 0 {
		fmt.Fprintf(b, "下一步  固定原两批复核 [%d]  %s\n", links[0].ItemIndex+1, reviewArgs(launch.forModule(module), fixed[0]))
		if latest != nil {
			fmt.Fprintf(b, "核对同一对象的最新观测  %s\n", reviewArgs(launch.forModule(module), latest))
		}
		if len(fixed) > 1 {
			b.WriteString("更多对象请用 --json 查看 next_actions，每页最多 10 条固定复核。\n")
		}
		return
	}
}

// Bind replaces a discovered handoff with its typed, read-only provider.
func Bind(ops []operator.Operation, module string, read Source, bound ...string) []operator.Operation {
	return bindProviders(ops, module, read, false, bound)
}

// BindWithReview opts a provider into the additional read-only review operation.
// Existing providers keep their original catalog and access declarations.
func BindWithReview(ops []operator.Operation, module string, read Source, bound ...string) []operator.Operation {
	return bindProviders(ops, module, read, true, bound)
}

func bindProviders(ops []operator.Operation, module string, read Source, review bool, bound []string) []operator.Operation {
	env := ""
	if len(bound) > 0 {
		env = bound[0]
	}
	sources := []Provider{{module, read}}
	items := []operator.Operation{operation(module, sources, env, review)}
	if review {
		items = append(items, reviewOperation(module, sources, nil, env))
	}
	for _, item := range items {
		if i := slices.IndexFunc(ops, func(o operator.Operation) bool { return o.ID == item.ID }); i >= 0 {
			ops[i] = item
		} else {
			ops = append(ops, item)
		}
	}
	return ops
}

// OverviewOperation uses host-projected sources only.
func OverviewOperation(sources []Provider) operator.Operation {
	return operation("netops", sources, "", true)
}

func patrolVersion(module string) int {
	if module == "netops" || module == "wireless" {
		return 2
	}
	return 1
}

func patrolSchema(module string) object {
	schema := operator.ResultSchemaFor[Page]()
	if patrolVersion(module) == 1 {
		omitLegacyEvents(schema)
	}
	return schema
}

// Item appears in both the top-level page and individual reports. Keep the
// reviewed v1 contracts intact for providers that do not publish events.
func omitLegacyEvents(schema any) {
	switch node := schema.(type) {
	case object:
		if props, _ := node["properties"].(object); props["rule"] != nil && props["subject"] != nil {
			delete(props, "event")
		}
		for _, child := range node {
			omitLegacyEvents(child)
		}
	case []any:
		for _, child := range node {
			omitLegacyEvents(child)
		}
	}
}

func operation(module string, sources []Provider, bound string, review bool) operator.Operation {
	id := module + ".patrol"
	token := object{"type": "string", "minLength": 1, "maxLength": 160}
	props := object{"before": token, "after": token, "limit": object{"type": "integer", "minimum": 1, "maximum": 100}, "cursor": token}
	props["change"] = object{"type": "array", "minItems": 1, "maxItems": len(changeTypes), "items": object{"type": "string", "enum": slices.Clone(changeTypes)}}
	props["rule"] = token
	for _, k := range []string{"issues", "changes", "failures_only", "detail"} {
		props[k] = object{"type": "boolean"}
	}
	if bound == "" {
		props["environment"] = object{"type": "string", "pattern": bootstrap.EnvironmentNamePattern}
	}
	if module == "netops" {
		props["module"] = object{"type": "string", "pattern": "^[a-z]+$"}
	}
	if module == "netops" || module == "wireless" {
		props["event"] = object{"type": "string", "pattern": "^[eg]_[0-9a-f]{32}$", "description": "复查本次授权范围内的事件或关联组，未命中不表示已恢复"}
		props["focus"] = object{"type": "string", "enum": slices.Clone(wirelessTopics), "description": "聚焦 AP 或主备关系，总览须指定 module=wireless"}
	}
	if module == "netops" || module == "fabric" {
		props["region"] = token
	}
	schema := object{"type": "object", "properties": props, "additionalProperties": false}
	validate := operator.InputValidator(schema)
	op := operator.Operation{ID: id, Effect: "read", Description: description(module) + "。无参数可查，before 与 after 成对固定同类证据。规则命中不证明业务中断。按 next_action 在相同授权下复核。", Usage: module + " patrol", Route: []string{module, "patrol"}, InputSchema: schema, OutputSchema: patrolSchema(module)}
	op.Invoke = func(ctx context.Context, args object) (object, error) {
		if args == nil {
			args = object{}
		}
		if err := validate(args); err != nil {
			return nil, err
		}
		var o Options
		b, err := json.Marshal(args)
		if err != nil || json.Unmarshal(b, &o) != nil {
			return nil, operator.ErrArguments
		}
		env, managed, err := invocationEnvironment(ctx, bound, o.Environment)
		if err != nil {
			return nil, err
		}
		o.Environment = env
		p, err := run(ctx, module, sources, bootstrap.Env{}, o, runMode{assistant: true, handoff: review})
		if err != nil {
			return nil, err
		}
		doc := p.document(ctx, module, managed)
		if actions, ok := doc["next_actions"].([]object); !review && ok && len(actions) == 0 {
			doc["next_actions"] = []any{}
		}
		return doc, nil
	}
	return op.WithResultVersions(patrolVersion(module))
}

func (p Page) renderEmpty(b *strings.Builder, o Options) {
	if p.Matched == 0 && o.Event != "" {
		b.WriteString("本次未找到该事件或关联组，不能据此确认恢复。\n")
	} else if p.Matched == 0 && (o.Changes || len(o.Change) > 0) && slices.ContainsFunc(p.Reports, func(r Report) bool { return !r.Comparable }) {
		b.WriteString("缺少可比证据，不能判断新增或恢复。\n")
	} else if p.Matched == 0 && o.filtered() {
		b.WriteString("当前筛选没有命中。统计与缺口仍覆盖完整授权范围。\n")
	}
}
