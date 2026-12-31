package patrol

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/operator"
)

// ReviewCase limits a handoff to relevant sources. Related observations alone
// never establish that the same endpoint was involved across those sources.
type ReviewCase struct {
	Name    string
	Sources []string
	Steps   []string
}

type reviewOptions struct {
	Options
	Basis      string   `json:"basis,omitempty"`
	Pins       []string `json:"pins,omitempty"`
	SubjectKey string   `json:"subject_key,omitempty"`
	Case       string   `json:"case,omitempty"`
}

// Verdict describes only one layer. A pass is never propagated to another layer.
type Verdict struct {
	Status     string    `json:"status"`
	ObservedAt time.Time `json:"observed_at,omitzero"`
	Evidence   []string  `json:"evidence,omitempty"`
	Gaps       []string  `json:"gaps,omitempty"`
}

// Verification can only come from previously recorded, authorized domain
// evidence. It is not an operator or CLI argument.
type Verification struct {
	Environment, Module, Region, Rule, Identity string
	ServiceScope, Execution, Reference, Result  string
	At, ValidUntil                              time.Time
}

// ReviewItem separates a historical finding from three independent current verdicts.
type ReviewItem struct {
	DecisionMode  string    `json:"decision_mode,omitempty"`
	EvaluatedAt   time.Time `json:"evaluated_at,omitzero"`
	Basis         string    `json:"basis,omitempty"`
	canReplay     bool      // Verified in the complete source before merging or slicing.
	Module        string    `json:"module"`
	Region        string    `json:"region,omitempty"`
	Subject       string    `json:"subject"`
	SubjectKey    string    `json:"subject_key"`
	Rule          string    `json:"rule"`
	Severity      string    `json:"severity"`
	Summary       string    `json:"summary"`
	Before        string    `json:"before,omitempty"`
	After         string    `json:"after,omitempty"`
	Historical    string    `json:"observed_status"`
	ObservedAt    time.Time `json:"observed_at,omitzero"`
	Change        string    `json:"change"`
	Impact        int       `json:"impact,omitempty"`
	Unit          string    `json:"unit,omitempty"`
	Configuration Verdict   `json:"configuration"`
	Runtime       Verdict   `json:"runtime"`
	Service       Verdict   `json:"service"`
	Verify        []string  `json:"verification_steps,omitempty"`
}

// ReviewSource records the selected pair and scope for one cadence.
type ReviewSource struct {
	RequestedSubjectKey string         `json:"requested_subject_key,omitempty"`
	Region              string         `json:"region,omitempty"`
	RequestedBefore     string         `json:"requested_before,omitempty"`
	RequestedAfter      string         `json:"requested_after,omitempty"`
	Module              string         `json:"module"`
	Selection           string         `json:"selection,omitempty"`
	Source              string         `json:"source"`
	Before              string         `json:"before,omitempty"`
	After               string         `json:"after,omitempty"`
	ObservedAt          time.Time      `json:"observed_at,omitzero"`
	Checked             int            `json:"checked"`
	Coverage            map[string]int `json:"coverage,omitempty"`
	Comparable          bool           `json:"comparable"`
	Gaps                []string       `json:"gaps"`
}

// ReviewPage lists authorized results only, without implying fleet-wide health.
type ReviewPage struct {
	Handoffs        []Handoff      `json:"handoffs,omitempty"`
	implicit        bool           // Keep the implicit standalone default on its original resolution path.
	Environment     string         `json:"environment"`
	Scope           string         `json:"scope"`
	Case            string         `json:"case,omitempty"`
	Steps           []string       `json:"handoff,omitempty"`
	Reports         []ReviewSource `json:"reports"`
	Items           []ReviewItem   `json:"items"`
	Matched         int            `json:"matched"`
	CurrentFailures int            `json:"current_failures"`
	Pending         int            `json:"service_not_verified"`
	NextCursor      string         `json:"next_cursor,omitempty"`
}

func (i ReviewItem) active() bool {
	return i.Configuration.Status == "fail" || i.Runtime.Status == "fail" || i.Service.Status == "fail"
}

func (p ReviewPage) status() string {
	if slices.ContainsFunc(p.Reports, func(r ReviewSource) bool { return len(r.Gaps) > 0 }) {
		return "partial"
	}
	if p.CurrentFailures > 0 {
		return "findings"
	}
	if p.Pending > 0 || p.Matched == 0 {
		return "needs_review"
	}
	return "ok"
}

func (v *Verification) matches(q Query, i Item) bool {
	return v != nil && i.Identity != "" && i.Rule != "" && i.ServiceScope != "" &&
		v.Environment == q.Environment && v.Module == q.Module && v.Region == i.Region &&
		v.Rule == i.Rule && v.Identity == i.Identity && v.ServiceScope == i.ServiceScope &&
		strings.TrimSpace(v.Execution) != "" && strings.TrimSpace(v.Reference) != "" &&
		(v.Result == "pass" || v.Result == "fail")
}

func verification(q Query, i Item, at time.Time) Verdict {
	v := i.Verification
	if !v.matches(q, i) || at.IsZero() || !v.At.After(at) || !v.At.After(i.RemediatedAt) ||
		v.At.After(q.Now) || !v.ValidUntil.After(q.Now) {
		return Verdict{Status: "not_verified", Gaps: []string{"end_to_end_evidence_required"}}
	}
	return Verdict{Status: v.Result, ObservedAt: v.At, Evidence: []string{v.Execution, v.Reference}}
}

// MatchesReview limits independently selected queries to the requested object.
// A provider must authorize and validate the source before applying this filter.
func (q Query) MatchesReview(ctx context.Context, i Item) bool {
	return !q.Review || q.SubjectKey == "" || subjectKey(ctx, q, i) == q.SubjectKey
}

func (i Item) keyIdentity(displayOnly bool) string {
	if i.Identity == "" || displayOnly {
		return i.Subject
	}
	return i.Identity
}

func subjectKey(ctx context.Context, q Query, i Item) string {
	// In assistant projections never expose a digest of an unredacted raw label.
	caller, _ := operator.CallerFrom(ctx)
	identity := i.keyIdentity(q.Assistant && len(caller.Key) == 0)
	data, _ := json.Marshal([]string{"review.v1", q.Environment, q.Module, i.Region, i.Rule, identity})
	if q.Assistant && len(caller.Key) > 0 {
		h := hmac.New(sha256.New, caller.Key)
		h.Write(data)
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func project(ctx context.Context, q Query, r Report, i Item) ReviewItem {
	at := i.ObservedAt
	if i.Unobserved {
		at = time.Time{}
	} else if at.IsZero() {
		at = r.ObservedAt
	}
	unknown := Verdict{Status: "not_verified", Gaps: []string{"no_matching_observation"}}
	row := ReviewItem{Module: q.Module, Region: i.Region, Subject: i.Subject, SubjectKey: subjectKey(ctx, q, i), Rule: i.Rule, Severity: i.Severity, Summary: i.Summary,
		Before: r.Before, After: r.After, Historical: i.Status, ObservedAt: at, Change: i.Change, Impact: i.Impact, Unit: i.Unit,
		Configuration: unknown, Runtime: unknown, Service: verification(q, i, at)}
	if i.Unobserved {
		row.Before = ""
		row.After = ""
	}
	if row.Service.Status == "not_verified" {
		row.Verify = i.Verify
		if len(row.Verify) == 0 {
			row.Verify = []string{"核对同一目标在故障或整改后的端到端结果，记录验证来源、时间与执行编号。"}
		}
	}
	v := Verdict{Status: i.Status, ObservedAt: at, Evidence: slices.Clone(i.Evidence), Gaps: slices.Clone(i.Gaps)}
	if !i.Unobserved && len(v.Evidence) == 0 && r.After != "" {
		v.Evidence = []string{r.After}
	}
	if len(v.Evidence) == 0 {
		v.Gaps = append(v.Gaps, "missing_reference")
	}
	if at.IsZero() || at.After(q.Now) {
		v.Gaps = append(v.Gaps, "invalid_evidence_time")
	}
	for _, g := range r.Gaps {
		switch g {
		case "last_round_incomplete", "scope_changed", "round_unavailable", "invalid_receipt", "invalid_skip_receipt",
			"latest_incomplete", "observation_unverified", "configuration_stale", "import_time_only":
			v.Gaps = append(v.Gaps, g)
		case "stale_evidence", "invalid_evidence_time":
			if i.ObservedAt.IsZero() {
				v.Gaps = append(v.Gaps, g)
			}
		}
		if strings.HasPrefix(g, "skipped_") {
			v.Gaps = append(v.Gaps, g)
		}
	}
	if v.Status == "unknown" || len(v.Gaps) > 0 {
		v.Status = "not_verified"
		row.Change = "incomparable"
		if len(v.Gaps) == 0 {
			v.Gaps = []string{"insufficient_evidence"}
		}
	}
	switch i.Layer {
	case "configuration":
		row.Configuration = v
	case "runtime":
		row.Runtime = v
	default:
		row.Change = "incomparable"
	}
	return row
}

func covers(q Query, i Item) bool {
	if q.AfterRound.Job == "" {
		return true
	}
	for _, dim := range i.Dimensions {
		if !slices.Contains(q.AfterRound.Dimensions, dim) || q.Before != "" && !slices.Contains(q.BeforeRound.Dimensions, dim) {
			return false
		}
	}
	return true
}

// A provider can omit a healthy object from its issue list. If another
// cadence subsequently covered the same dimensions, absence proves neither
// persistence nor recovery. Keep the old observation for replay, but require
// a newer object-level result before presenting a current verdict.
func (plan schedulePlan) qualifyCurrent(q Query, item Item, v *ReviewItem) {
	if q.AfterRound.Job == "" || len(item.Dimensions) == 0 {
		return
	}
	for _, other := range plan.choices {
		newer := other.query.AfterRound
		if newer.Job == q.AfterRound.Job || newer.Scope != q.AfterRound.Scope ||
			!newer.follows(q.Module, q.AfterRound) || q.Before != "" && !newer.follows(q.Module, q.BeforeRound) ||
			!covers(Query{AfterRound: newer}, item) {
			continue
		}
		layer := &v.Configuration
		if item.Layer == "runtime" {
			layer = &v.Runtime
		}
		layer.Status = "not_verified"
		layer.Gaps = append(layer.Gaps, "newer_round_unmatched")
		v.Change = "incomparable"
		return
	}
}

func reviewSource(choice Query, r *Report, gaps []string) ReviewSource {
	if choice.After != "" && (choice.Before != "" && r.Before == "" || r.After == "") {
		r.Gaps = append(r.Gaps, "round_unavailable")
		if r.After == "" {
			r.Gaps = append(r.Gaps, "after_not_verified")
		}
		if choice.Before != "" && r.Before == "" {
			r.Gaps = append(r.Gaps, "before_not_verified")
		}
	}
	if choice.AfterRound.Job != "" {
		r.Selection = choice.AfterRound.Job
	}
	r.Gaps = append(r.Gaps, gaps...)
	slices.Sort(r.Gaps)
	r.Gaps = slices.Compact(r.Gaps)
	if r.Gaps == nil {
		r.Gaps = []string{}
	}
	src := ReviewSource{Module: choice.Module, Region: choice.Region, Selection: r.Selection, Source: r.Source, Before: r.Before, After: r.After, ObservedAt: r.ObservedAt, Checked: r.Checked, Coverage: r.Coverage, Comparable: r.Comparable, Gaps: r.Gaps}
	if r.Before != choice.Before {
		src.RequestedBefore = choice.Before
	}
	if r.After != choice.After {
		src.RequestedAfter = choice.After
	}
	return src
}

func readReview(ctx context.Context, q Query, read Source) ([]ReviewSource, []ReviewItem, error) {
	q.Review = true
	var plan schedulePlan
	if q.After == "" {
		plan = scheduledPairs(ctx, q)
	}
	reports := plan.missing
	if len(plan.choices) == 0 {
		plan.choices = []scheduleChoice{{q, plan.allGaps}}
		reports = nil
	}
	var rows []ReviewItem
	index := make(map[[2]string]int)
	for _, pair := range plan.choices {
		choice := pair.query
		r, err := inspect(ctx, read, choice, false)
		if err != nil {
			return nil, nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		src := reviewSource(choice, &r, pair.gaps)
		if !choice.selectObject(ctx, &r) {
			src.Comparable = false
			src.Gaps = append(src.Gaps, "ambiguous_object")
			return append(reports, src), nil, nil
		}
		if !choice.checkBasis(ctx, r) {
			src.Comparable = false
			src.RequestedSubjectKey = choice.SubjectKey
			src.Gaps = append(src.Gaps, "review_basis_changed")
			return append(reports, src), nil, nil
		}
		replayable := r.replayable(ctx, choice)
		for pos, i := range r.Items {
			if !covers(choice, i) {
				if !slices.Contains(src.Gaps, "dimension_missing") {
					src.Gaps = append(src.Gaps, "dimension_missing")
				}
				continue
			}
			v := project(ctx, choice, r, i)
			plan.qualifyCurrent(choice, i, &v)
			configureReplay(ctx, &v, choice, i, replayable != nil && replayable[pos])
			rows = mergeVerdict(&src, rows, index, v, i.Layer)
		}
		reports = append(reports, src)
	}
	return reports, rows, nil
}

// A newer cadence can supersede a view only with a newer observation.
// Conflicting verdicts at the same instant are not independent confirmation.
func mergeVerdict(src *ReviewSource, rows []ReviewItem, index map[[2]string]int, v ReviewItem, layer string) []ReviewItem {
	k := [2]string{v.SubjectKey, layer}
	if n, ok := index[k]; ok {
		old := rows[n]
		if old.ObservedAt.Equal(v.ObservedAt) && old.Historical != v.Historical {
			// Neither batch wins by iteration order. Keep both pairs in
			// Reports and never turn the last row into a fixed handoff.
			v = v.conflict()
			src.Comparable = false
			if !slices.Contains(src.Gaps, "conflicting_observations") {
				src.Gaps = append(src.Gaps, "conflicting_observations")
			}
		} else if !v.ObservedAt.After(old.ObservedAt) {
			return rows
		}
		rows[n] = v
	} else {
		index[k] = len(rows)
		rows = append(rows, v)
	}
	return rows
}

func (i ReviewItem) conflict() ReviewItem {
	unverified := Verdict{Status: "not_verified", Gaps: []string{"conflicting_observations"}}
	return ReviewItem{
		Module: i.Module, Region: i.Region, Rule: i.Rule, Severity: i.Severity,
		Subject: i.Subject, SubjectKey: i.SubjectKey, ObservedAt: i.ObservedAt,
		Historical: "unknown", Change: "incomparable", Summary: "同一时刻的观测互相矛盾，无法确认状态",
		Configuration: unverified, Runtime: unverified, Service: unverified,
		Verify: []string{"核对各来源批次中同一对象的原始观测和设备时钟，再复核当前状态。"},
	}
}

func configureReplay(ctx context.Context, v *ReviewItem, q Query, i Item, ok bool) {
	v.canReplay = ok
	if i.DecisionInputs == "" {
		return
	}
	v.DecisionMode, v.EvaluatedAt = "current_conditions", i.EvaluatedAt
	if q.basis != "" {
		v.DecisionMode = "matched_conditions"
	}
	if ok {
		v.Basis = i.reviewBasis(ctx, q, v.SubjectKey)
		v.canReplay = v.Basis != ""
	}
}

func reviewRank(a, b ReviewItem) int {
	priority := func(i ReviewItem) int {
		if i.active() {
			return 0
		}
		if i.Historical == "fail" {
			return 1
		}
		return 2
	}
	urgent := func(i ReviewItem) int {
		if i.Change == "new" || i.Change == "worse" {
			return 0
		}
		return 1
	}
	sa, _ := assess.ParseSeverity(a.Severity)
	sb, _ := assess.ParseSeverity(b.Severity)
	return cmp.Or(cmp.Compare(priority(a), priority(b)), cmp.Compare(sb, sa), cmp.Compare(a.Unit, b.Unit), cmp.Compare(b.Impact, a.Impact), cmp.Compare(urgent(a), urgent(b)), cmp.Compare(a.SubjectKey, b.SubjectKey))
}

func review(ctx context.Context, module string, sources []Provider, cases []ReviewCase, layout bootstrap.Env, o reviewOptions, assistant bool) (ReviewPage, error) {
	page := ReviewPage{Scope: "authorized", Case: o.Case, Items: []ReviewItem{}}
	selected, steps, pins, err := o.caseScope(cases, sources)
	if err != nil {
		if len(o.Pins) > 0 {
			return ReviewPage{}, reviewConstraint("pins")
		}
		return ReviewPage{}, reviewConstraint("case")
	}
	page.Steps = steps
	err = walk(ctx, module, selected, layout, o.Options, assistant, func(child context.Context, q Query, read Source) error {
		page.Environment = q.Environment
		page.implicit = q.implicitDefault()
		targets := pins[q.Module]
		if len(targets) == 0 {
			targets = []reviewPin{{before: q.Before, after: q.After, key: o.SubjectKey, basis: o.Basis}}
		}
		for _, pin := range targets {
			if err := bindPin(&q, pin); err != nil {
				if len(o.Pins) > 0 {
					return reviewConstraint("pins")
				}
				return reviewConstraint("basis")
			}
			if err := readSource(child, &page, q, read, o, module == "netops" && o.Module == ""); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return ReviewPage{}, err
	}
	if len(page.Reports) == 0 && o.SubjectKey != "" && page.Environment != "" && module == "netops" && o.Module == "" {
		page.Reports = []ReviewSource{{Module: module, Source: "selection", RequestedSubjectKey: o.SubjectKey, Gaps: []string{"pinned_object_unavailable"}}}
	}
	if len(page.Reports) == 0 {
		return ReviewPage{}, operator.ErrDenied
	}
	return page.slice(ctx, o)
}

func readSource(ctx context.Context, page *ReviewPage, q Query, read Source, o reviewOptions, aggregate bool) error {
	reports, rows, err := readReview(ctx, q, read)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !aggregate {
			return err
		}
		if errors.Is(err, operator.ErrDenied) {
			return nil
		}
		reports = []ReviewSource{{
			Module: q.Module, Source: "unavailable", Gaps: []string{"source_unavailable"},
			RequestedBefore: q.Before, RequestedAfter: q.After,
		}}
	}
	if q.SubjectKey != "" {
		rows = slices.DeleteFunc(rows, func(row ReviewItem) bool {
			return row.SubjectKey != q.SubjectKey || o.Rule != "" && row.Rule != o.Rule ||
				q.Region != "" && row.Region != q.Region ||
				q.Before != "" && (row.Before != q.Before || row.After != q.After)
		})
		if len(rows) == 0 && aggregate && len(o.Pins) == 0 {
			return nil
		}
		if len(rows) == 0 && len(reports) > 0 && !slices.Contains(reports[0].Gaps, "review_basis_changed") {
			reports[0].RequestedSubjectKey = q.SubjectKey
			reports[0].Gaps = append(reports[0].Gaps, "pinned_object_unavailable")
		}
	}
	includeReview(page, o, reports, rows)
	return nil
}

func includeReview(page *ReviewPage, o reviewOptions, reports []ReviewSource, rows []ReviewItem) {
	page.Reports = append(page.Reports, reports...)
	for _, row := range rows {
		if o.Rule != "" && row.Rule != o.Rule || o.SubjectKey != "" && row.SubjectKey != o.SubjectKey {
			continue
		}
		if row.active() {
			page.CurrentFailures++
		}
		if row.Service.Status == "not_verified" {
			page.Pending++
		}
		page.Items = append(page.Items, row)
	}
}

func (p ReviewPage) slice(ctx context.Context, o reviewOptions) (ReviewPage, error) {
	slices.SortStableFunc(p.Items, reviewRank)
	p.Matched = len(p.Items)
	limit := o.Limit
	if limit == 0 {
		limit = 10
	}
	start := 0
	cursor := o.Cursor
	o.Cursor = ""
	if cursor != "" || len(p.Items) > limit {
		caller, _ := operator.CallerFrom(ctx)
		// Live schedule clocks advance on every page. The verdict and its evidence
		// still participate in the cursor, even when the clock itself is volatile.
		stable := p
		stable.Items = slices.Clone(p.Items)
		for n := range stable.Items {
			row := &stable.Items[n]
			if row.DecisionMode == "current_conditions" && !row.EvaluatedAt.IsZero() {
				row.EvaluatedAt = time.Time{}
				row.Basis = ""
			}
		}
		data, err := json.Marshal([]any{"review.v1", caller.Actor, caller.TokenID, caller.PolicyDigest, o, stable})
		if err != nil {
			return ReviewPage{}, err
		}
		key := fmt.Sprintf("%x", sha256.Sum256(data))
		if cursor != "" {
			s, sig, ok := strings.Cut(cursor, ".")
			n, err := strconv.Atoi(s)
			if err != nil || !ok || n <= 0 || n >= len(p.Items) || sig != pageKey(key, n) {
				return ReviewPage{}, operator.ErrArguments
			}
			start = n
		}
		if end := min(len(p.Items), start+limit); end < len(p.Items) {
			p.NextCursor = fmt.Sprintf("%d.%s", end, pageKey(key, end))
		}
	}
	p.Items = p.Items[start:min(len(p.Items), start+limit)]
	return p, nil
}
