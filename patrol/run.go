package patrol

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store/environment"
	"github.com/gatework/netops/v2/term"
)

// Provider binds a domain's offline reader. The aggregate never calls a CLI runner.
type Provider struct {
	Module string
	Read   Source
}

// Options selects an inspection. Pagination is over the filtered, ranked scope.
type Options struct {
	Event        string   `json:"event,omitempty"`
	Focus        string   `json:"focus,omitempty"`
	Environment  string   `json:"environment,omitempty"`
	Module       string   `json:"module,omitempty"`
	Region       string   `json:"region,omitempty"`
	Before       string   `json:"before,omitempty"`
	After        string   `json:"after,omitempty"`
	Issues       bool     `json:"issues,omitempty"`
	Change       []string `json:"change,omitempty"`
	Rule         string   `json:"rule,omitempty"`
	Changes      bool     `json:"changes,omitempty"`
	FailuresOnly bool     `json:"failures_only,omitempty"`
	Detail       bool     `json:"detail,omitempty"`
	Limit        int      `json:"limit,omitempty"`
	Cursor       string   `json:"cursor,omitempty"`
}

// Page separates authorized coverage from the visible slice of prioritized findings.
type Page struct {
	Handoffs          []Handoff `json:"handoffs,omitempty"`
	implicit          bool      // No standalone default profile exists to name explicitly.
	Environment       string    `json:"environment"`
	Scope             string    `json:"scope"`
	AsOf              time.Time `json:"as_of"`
	Reports           []Report  `json:"reports"`
	Total             int       `json:"total"`
	Matched           int       `json:"matched"`
	Failures          int       `json:"failures"`
	NeedsVerification int       `json:"needs_verification"` // subset of failures, before filtering
	Changes           int       `json:"changes"`
	Unknown           int       `json:"unknown"`
	Differences       int       `json:"differences"`
	Items             []Item    `json:"items"`
	NextCursor        string    `json:"next_cursor,omitempty"`
}

type accessKey struct{}

// Access projects a source using the exact same policy as its direct operation.
type Access func(context.Context, string) (context.Context, bool)

// WithAccess binds a per-request, fail-closed projection to aggregate reads.
func WithAccess(ctx context.Context, a Access) context.Context {
	return context.WithValue(ctx, accessKey{}, a)
}

func (o Options) validFocus(module string) bool {
	return o.Focus == "" || slices.Contains(wirelessTopics, o.Focus) && (module == "wireless" || module == "netops" && o.Module == "wireless")
}
func (o Options) valid(module string) bool {
	for _, token := range []string{o.Module, o.Region, o.Before, o.After, o.Rule, o.Event, o.Cursor, o.Environment} {
		if token != "" && strings.TrimSpace(token) == "" {
			return false
		}
	}
	if !o.validFocus(module) || o.Event != "" && !o.validEvent(module) {
		return false
	}
	if o.Changes && len(o.Change) > 0 || len(o.Change) > len(changeTypes) {
		return false
	}
	for _, state := range o.Change {
		if !slices.Contains(changeTypes, state) {
			return false
		}
	}
	return o.Limit >= 0 && o.Limit <= 100 && !(o.Issues && o.FailuresOnly) &&
		(o.Before == "") == (o.After == "") && (o.Before == "" || o.Before != o.After && (module != "netops" || o.Module != "")) &&
		(o.Region == "" || module == "fabric" || module == "netops" && o.Module == "fabric")
}

// Only providers that opt into review can offer handoffs. Legacy Bind
// must not read extra receipts or suggest an operation it never registered.
type runMode struct {
	assistant, handoff bool
}

func run(ctx context.Context, module string, sources []Provider, layout bootstrap.Env, opts Options, mode runMode) (Page, error) {
	var page Page
	var reports []Report
	rounds := make(map[string]Round)
	err := walk(ctx, module, sources, layout, opts, mode.assistant, func(child context.Context, q Query, read Source) error {
		page.AsOf, page.Environment, page.Scope = q.Now, q.Environment, "authorized"
		page.implicit = q.implicitDefault()
		report, err := inspect(child, read, q, mode.handoff)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if module != "netops" || opts.Module != "" {
				return err
			}
			if errors.Is(err, operator.ErrDenied) {
				return nil
			}
			report = Report{Module: q.Module, Source: "unavailable", Gaps: []string{"source_unavailable"}}
		}
		reports = append(reports, report)
		if report.round.Job != "" {
			rounds[report.Module] = report.round
		}
		return nil
	})
	if err != nil {
		return Page{}, err
	}
	var all []Item
	for _, report := range reports {
		if report.Link != nil && len(rounds) > 0 {
			if err := report.Link(ctx, maps.Clone(rounds), &report); err != nil {
				return Page{}, err
			}
		}
		report.Link = nil
		prepareEvents(page.Environment, page.AsOf, &report)
		all = include(&page, report, opts, all)
	}
	if len(page.Reports) == 0 {
		return Page{}, operator.ErrDenied
	}
	page.Items = []Item{}
	return page.paginate(ctx, opts, all)
}

// walk authorizes each provider before any receipts, coverage or identities are read.
func walk(ctx context.Context, module string, sources []Provider, layout bootstrap.Env, opts Options, assistant bool, visit func(context.Context, Query, Source) error) error {
	if !opts.valid(module) {
		return operator.ErrArguments
	}
	layout, name, profile, path, err := resolve(ctx, module, layout, opts)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	var permitted bool
	access, _ := ctx.Value(accessKey{}).(Access)

	for _, p := range sources {
		if opts.Module != "" && opts.Module != p.Module {
			continue
		}
		child := ctx
		if module == "netops" && assistant {
			if access == nil {
				return operator.ErrDenied
			}
			var ok bool
			child, ok = access(ctx, p.Module)
			if !ok {
				continue
			}
		}
		env := layout
		env.App = p.Module
		q := Query{Environment: name, Profile: profile, Layout: env, Path: path, Module: p.Module, Now: now, Before: opts.Before, After: opts.After, Region: opts.Region, Focus: opts.Focus, Assistant: assistant, Filtered: opts.Event != "" || opts.Rule != "" || opts.Changes || len(opts.Change) > 0 || opts.FailuresOnly}
		permitted = true
		if err := visit(child, q, p.Read); err != nil {
			return err
		}
	}
	if !permitted {
		return operator.ErrDenied
	}
	return nil
}

func resolve(ctx context.Context, module string, layout bootstrap.Env, opts Options) (bootstrap.Env, string, *bootstrap.Environment, string, error) {
	if layout.Environ == nil && layout.Home == "" {
		layout.Environ = bootstrap.Environ(os.Environ())
		layout.Home, _ = os.UserHomeDir()
	}
	layout.App = module
	name, source, profile, err := layout.ApplicationEnvironment(ctx, opts.Environment)
	if err != nil {
		return layout, "", nil, "", err
	}
	if !layout.Managed() && profile == nil {
		configured := name
		if source == "default" {
			configured = ""
		}
		profile, err = layout.ReadEnvironment(ctx, opts.Environment, configured)
		if err != nil {
			return layout, "", nil, "", err
		}
	}
	path, err := environment.Path(layout.DatabaseTarget(name), name)
	if err != nil {
		return layout, "", nil, "", err
	}

	return layout, name, profile, path, nil
}

func include(page *Page, report Report, opts Options, all []Item) []Item {
	for _, item := range report.Items {
		item.Module = report.Module
		if !assessSeverity(item.Severity) {
			item.Severity = "info"
		}
		switch item.Status {
		case "fail":
			page.Failures++
			if item.Confirmation == "needs_verification" {
				page.NeedsVerification++
			}
		case "difference":
			page.Differences++
		case "pass":
		default:
			item.Status = "unknown"
			item.Change = "incomparable"
			page.Unknown++
		}
		changed := isChange(item.Change)
		if changed {
			page.Changes++
		}
		page.Total++
		if !opts.matches(item) {
			continue
		}
		all = append(all, item)
	}
	report.Items = []Item{}
	if report.Gaps == nil {
		report.Gaps = []string{}
	}
	page.Reports = append(page.Reports, report)
	return all
}

func assessSeverity(name string) bool { _, err := assess.ParseSeverity(name); return err == nil }

func inspect(ctx context.Context, read Source, q Query, handoff bool) (Report, error) {
	var gaps []string
	var newer []Round
	if q.After == "" && !q.Review {
		q, gaps, newer = scheduled(ctx, q, handoff)
	}
	r, err := read(ctx, q)
	if err != nil {
		return Report{}, err
	}
	r.Module = q.Module
	if r.Source == "" {
		r.Source = "observation"
	}
	if q.After != "" {
		if r.After != "" && r.After != q.After || r.Before != "" && r.Before != q.Before {
			return Report{}, operator.ErrArguments
		}
		r.Selection = "pinned"
		if q.Scheduled {
			r.Selection = q.AfterRound.Job
			r.round = linkedRound(q, r, gaps)
		}
		if r.After == "" || r.Before == "" {
			r.Comparable = false
		}
	} else {
		r.Comparable = false
		gaps = append(gaps, "regular_pair_unverified")
	}
	prepare := handoff && q.Before != "" && q.After != ""
	if !r.Comparable || prepare || q.Module == "wireless" || r.Link != nil {
		r.cloneItems()
	}
	if !r.Comparable {
		for i := range r.Items {
			r.Items[i].Change = "incomparable"
		}
		if len(gaps)+len(r.Gaps) == 0 {
			gaps = append(gaps, "comparison_unavailable")
		}
	}
	if r.Checked == 0 && len(r.Items) == 0 && len(r.Gaps) == 0 {
		gaps = append(gaps, "no_observations")
	}
	r.Gaps = append(slices.Clone(r.Gaps), gaps...)
	slices.SortFunc(r.Gaps, rankGap)
	r.Gaps = slices.Compact(r.Gaps)
	if prepare {
		r.newer = newer
		r.prepareReview(ctx, q)
	}
	return r, nil
}

// A source may reuse its snapshot. Keep event projections, review keys and
// authorized uplink joins private to this request.
func (r *Report) cloneItems() {
	r.Items = slices.Clone(r.Items)
	if r.Link == nil {
		return
	}
	for i := range r.Items {
		if source := r.Items[i].Correlation; source != nil {
			link := *source
			link.UplinkEvidence = slices.Clone(source.UplinkEvidence)
			r.Items[i].Correlation = &link
		}
	}
}

func rankGap(a, b string) int {
	if a == b {
		return 0
	}
	if a == "last_round_incomplete" {
		return -1
	}
	if b == "last_round_incomplete" {
		return 1
	}
	return cmp.Compare(a, b)
}

var changeTypes = []string{"new", "worse", "persistent", "resolved", "improved", "unchanged", "incomparable"}

func (o Options) matches(i Item) bool {
	if o.Event != "" && !i.Event.matches(o.Event) {
		return false
	}
	if o.Focus != "" && !slices.Contains(i.Topics, o.Focus) {
		return false
	}
	if len(o.Change) > 0 && !slices.Contains(o.Change, i.Change) || o.Rule != "" && i.Rule != o.Rule {
		return false
	}
	return (!o.Changes || isChange(i.Change)) && (!o.FailuresOnly || i.Status == "fail") && (!o.Issues || i.Status != "pass")
}

func isChange(v string) bool {
	switch v {
	case "new", "worse", "improved", "resolved":
		return true
	}
	return false
}
func priority(v Item) int {
	switch v.Status {
	case "fail":
		return 0
	case "difference":
		return 1
	case "unknown":
		return 2
	}
	return 3
}
func rank(a, b Item) int {
	sa, _ := assess.ParseSeverity(a.Severity)
	sb, _ := assess.ParseSeverity(b.Severity)
	urgent := func(i Item) int {
		if i.Change == "new" || i.Change == "worse" {
			return 0
		}
		return 1
	}
	return cmp.Or(cmp.Compare(priority(a), priority(b)), cmp.Compare(urgency(a), urgency(b)), cmp.Compare(sb, sa), cmp.Compare(b.Impact, a.Impact), cmp.Compare(urgent(a), urgent(b)),
		cmp.Compare(a.Module, b.Module), cmp.Compare(a.Region, b.Region), cmp.Compare(a.Event.reference(), b.Event.reference()), cmp.Compare(a.Subject, b.Subject), cmp.Compare(a.Rule, b.Rule), cmp.Compare(a.Summary, b.Summary))
}

func (p Page) paginate(ctx context.Context, o Options, items []Item) (Page, error) {
	slices.SortStableFunc(items, rank)
	p.Matched = len(items)
	limit := o.Limit
	if limit == 0 {
		limit = 10
		if o.Detail {
			limit = 50
		}
	}
	start := 0
	cursor := o.Cursor
	o.Cursor = ""
	// A copyable continuation makes the resolved environment explicit, even
	// if the first request relied on the current default.
	o.Environment = p.Environment
	// No private data is encoded in the cursor. Reproject before checking it. A
	// changed policy, scope, selected pair, ranking or evidence invalidates it.
	if cursor != "" || len(items) > limit {
		c, _ := operator.CallerFrom(ctx)
		h := sha256.New()
		enc := json.NewEncoder(h)
		if err := enc.Encode([]any{"patrol.v1", p.Environment, c.Actor, c.TokenID, c.PolicyDigest, o, p.Reports, items}); err != nil {
			return Page{}, err
		}
		key := fmt.Sprintf("%x", h.Sum(nil))
		if cursor != "" {
			off, sig, ok := strings.Cut(cursor, ".")
			n, err := strconv.Atoi(off)
			if !ok || err != nil || n <= 0 || n >= len(items) || sig != pageKey(key, n) {
				return Page{}, operator.ErrArguments
			}
			start = n
		}
		if end := min(len(items), start+limit); end < len(items) {
			p.NextCursor = fmt.Sprintf("%d.%s", end, pageKey(key, end))
		}
	}
	p.Items = append(p.Items, items[start:min(len(items), start+limit)]...)
	return p, nil
}
func pageKey(key string, n int) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key+"/"+strconv.Itoa(n))))
}

func (p Page) status() string {
	incomplete := p.Unknown > 0 || slices.ContainsFunc(p.Reports, func(r Report) bool { return len(r.Gaps) > 0 })
	return term.AssessmentStatus(incomplete, p.Failures > 0, p.Differences > 0)
}

// Only bind the visible page. A source may share pointers between reads,
// so never mutate its arguments, including on concurrent managed calls.
func (p Page) bindActions(bound bool) (Page, []*NextAction) {
	actions := []*NextAction{}
	bind := func(a *NextAction, suggest bool) *NextAction {
		if a == nil {
			return nil
		}
		out := *a
		out.Arguments = make(map[string]string, len(a.Arguments)+1)
		maps.Copy(out.Arguments, a.Arguments)
		delete(out.Arguments, "environment")
		if !bound {
			out.Arguments["environment"] = p.Environment
		}
		if suggest {
			actions = append(actions, &out)
		}
		return &out
	}
	p.Items = slices.Clone(p.Items)
	p.Reports = slices.Clone(p.Reports)
	for i := range p.Reports {
		r := &p.Reports[i]
		r.NextAction = bind(r.NextAction, true)
		if r.ObservationCoverage != nil {
			c := *r.ObservationCoverage
			c.NextAction = bind(c.NextAction, true)
			r.ObservationCoverage = &c
			if c.Reference == nil {
				continue
			}
			ref := *c.Reference
			ref.Checks = slices.Clone(ref.Checks)
			for j := range ref.Checks {
				ref.Checks[j].NextAction = bind(ref.Checks[j].NextAction, true)
			}
			c.Reference = &ref
		}
	}
	for i := range p.Items {
		p.Items[i].NextAction = bind(p.Items[i].NextAction, i == 0)
	}
	return p, actions
}

func (p Page) document(ctx context.Context, module string, bound bool) map[string]any {
	p, suggestions := p.bindActions(bound)
	actions, latest, links := p.reviewLinks(module, bound)
	p.Handoffs = links
	if latest != nil {
		actions = append(actions, latest)
	}
	actions = append(actions, p.nextActions(!bound)...)
	for _, a := range suggestions {
		actions = append(actions, object{"operation": a.Operation, "arguments": a.Arguments, "purpose": a.Purpose})
	}
	id := module + ".patrol"
	issues := []map[string]string{}
	evidence := []string{}
	for _, r := range p.Reports {
		for _, code := range r.Gaps {
			issues = append(issues, map[string]string{"module": r.Module, "code": code})
		}
		for _, round := range r.newer {
			issues = append(issues, map[string]string{"module": r.Module, "code": "newer_cadence_available", "selection": round.Job, "finished_at": round.Finished.UTC().Format(time.RFC3339Nano), "message": "其他周期有更新回执，本次比较范围未变。复核同一对象后再判断当前状态。"})
		}
		for _, ref := range []string{r.Before, r.After} {
			if ref != "" {
				evidence = append(evidence, ref)
			}
		}
	}
	return term.OperationDocument(id, term.RequestID(ctx), map[string]any{"schema": fmt.Sprintf("%s.v%d", id, patrolVersion(module)), "status": p.status(), "generated": p.AsOf, "result": p, "evidence": evidence, "issues": issues, "next_actions": actions})
}

func linkedRound(q Query, r Report, gaps []string) Round {
	if r.After == q.After && r.After != "" && q.AfterRound.Collection != "" && len(r.Gaps) == 0 && len(gaps) == 0 {
		return q.AfterRound
	}
	return Round{}
}
