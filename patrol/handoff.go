package patrol

import (
	"context"
	"crypto/sha256"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/term"
)

// A fixed review must identify exactly one row in its original source.
// Count before dimension filtering, merging cadences or paginating. Include
// rows without an identity in the collision check because a provider can
// still return a matching display label while replaying the subject key.
func (r *Report) replayable(ctx context.Context, q Query) []bool {
	if r.Before == r.After || !reviewToken(r.Before) || !reviewToken(r.After) {
		return nil
	}
	caller, _ := operator.CallerFrom(ctx)
	// Keep the existing unkeyed, display-only review projection. A patrol
	// handoff requires a caller key on the operator surface.
	if q.Assistant && (!q.Review || len(caller.Key) != 0) &&
		(len(caller.Key) != sha256.Size || caller.Environment != q.Environment) {
		return nil
	}
	ok := make([]bool, len(r.Items))
	seen := make(map[[3]string]int, len(r.Items))
	for n, i := range r.Items {
		key := [3]string{i.keyIdentity(q.Assistant && len(caller.Key) == 0), i.Rule, i.Region}
		if prev, found := seen[key]; found {
			ok[prev] = false
			continue
		}
		seen[key] = n
		ok[n] = !i.Unobserved && i.identified() && key[0] != "" && reviewToken(i.Rule) &&
			(q.Region == "" || q.Region == i.Region) &&
			(i.Region == "" || q.Module == "fabric" && reviewToken(i.Region))
	}
	return ok
}

func (r *Report) prepareReview(ctx context.Context, q Query) {
	replayable := r.replayable(ctx, q)
	for n := range r.Items {
		i := &r.Items[n]
		i.reviewKey, i.basis = "", ""
		if replayable != nil && replayable[n] && i.isReviewIssue() {
			i.reviewKey = subjectKey(ctx, q, *i)
			i.basis = i.reviewBasis(ctx, q, i.reviewKey)
			if i.DecisionInputs != "" && i.basis == "" {
				i.reviewKey = ""
			}
		}
	}
}

// An unknown result can still have traceable evidence. An inspection link
// must neither promote that status nor infer a target from a display label.
func (i Item) isReviewIssue() bool {
	switch i.Status {
	case "fail", "difference":
		return true
	case "unknown":
		return slices.ContainsFunc(i.Evidence, func(id string) bool { return strings.TrimSpace(id) != "" })
	}
	return false
}

func (i Item) identified() bool {
	return strings.TrimSpace(i.Identity) != "" && utf8.ValidString(i.Identity) && !slices.ContainsFunc(i.Gaps, ambiguousSubject)
}

func ambiguousSubject(gap string) bool {
	return strings.Contains(gap, "ambiguous") || gap == "duplicate_outcome" || gap == "missing_identity"
}

func reviewToken(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 160 && term.SingleLine(s) == s
}

// A later receipt is a reason to check, not evidence that this object was
// observed or that the problem was resolved. Only review evaluates that.
func (r *Report) newerCadence(item Item) string {
	if len(item.Dimensions) == 0 {
		return ""
	}
	for _, round := range r.newer {
		if covers(Query{AfterRound: round}, item) {
			return round.Job
		}
	}
	return ""
}

// Handoff connects a visible row to a review action in the same response.
// Both indices are zero-based. Actions without a link are domain suggestions.
type Handoff struct {
	ItemIndex   int    `json:"item_index"`
	ActionIndex int    `json:"action_index"`
	Mode        string `json:"mode"`
}

const maxPatrolLinks = 10

// Preserve the ranking of the visible page. Keep the optional rolling
// recheck separate so a second fixed issue can never be mistaken for it.
func (p Page) reviewLinks(module string, bound bool) (fixed []object, latest object, links []Handoff) {
	fixed = []object{}
	seen := make(map[string]bool)
	for pos, i := range p.Items {
		if i.reviewKey == "" || seen[i.reviewKey] {
			continue
		}
		n := slices.IndexFunc(p.Reports, func(r Report) bool { return r.Module == i.Module })
		if n < 0 {
			continue
		}
		r := p.Reports[n]
		seen[i.reviewKey] = true
		target := ReviewItem{Module: i.Module, Region: i.Region, Rule: i.Rule, SubjectKey: i.reviewKey, Basis: i.basis, Before: r.Before, After: r.After}
		links = append(links, Handoff{ItemIndex: pos, ActionIndex: len(fixed), Mode: "fixed"})
		fixed = append(fixed, target.action(module, p.Environment, bound || p.implicit))
		if len(fixed) == 1 && r.newerCadence(i) != "" {
			target.Before, target.After = "", ""
			latest = target.action(module, p.Environment, bound || p.implicit)
		}
		if len(fixed) == maxPatrolLinks {
			break
		}
	}
	if latest != nil {
		links = append(links, Handoff{ItemIndex: links[0].ItemIndex, ActionIndex: len(fixed), Mode: "latest"})
	}
	return fixed, latest, links
}

func (p Page) followUp(module string, bound bool) []object {
	fixed, latest, _ := p.reviewLinks(module, bound)
	if latest != nil {
		fixed = append(fixed, latest)
	}
	return fixed
}

func (i ReviewItem) action(module, environment string, bound bool) object {
	args := object{"rule": i.Rule}
	if i.Before != "" && i.After != "" {
		args["before"], args["after"] = i.Before, i.After
		if i.Basis != "" {
			args["basis"] = i.Basis
		}
	}
	if i.SubjectKey != "" {
		args["subject_key"] = i.SubjectKey
	}
	if !bound {
		args["environment"] = environment
	}
	if module == "netops" {
		args["module"] = i.Module
	}
	if i.Module == "fabric" && i.Region != "" {
		args["region"] = i.Region
	}
	return object{"operation": module + ".review", "arguments": args}
}

func reviewShell(module string, action object) string {
	return reviewArgs([]string{module}, action)
}
func reviewArgs(prefix []string, action object) string {
	args, _ := action["arguments"].(object)
	cmd := append(slices.Clone(prefix), "review")
	for _, key := range []string{"environment", "module", "region", "before", "after", "rule", "subject_key", "basis"} {
		if v, ok := args[key].(string); ok {
			flag := strings.ReplaceAll(key, "_", "-")
			if flag == "region" {
				flag = "fabric"
			}
			cmd = append(cmd, "--"+flag, v)
		}
	}
	return term.ShellCommand(cmd)
}

const reselectHelp = "对象标识仅限原身份与授权范围。请在当前授权下手动列出原两批同规则、同区域的候选，核对原证据后选用新标识。无法唯一确认时停止。"

// This is a manual hint on a failed pin. Never submit it, retry the read
// unpinned, or turn it into an automatic continuation.
func (r ReviewSource) reselect(module, environment string, o reviewOptions, bound bool) object {
	if r.RequestedSubjectKey == "" || !reviewToken(o.Rule) || !reviewToken(o.Before) || !reviewToken(o.After) ||
		r.Module == "netops" || r.Region != o.Region || (o.Region != "" && !reviewToken(o.Region)) {
		return nil
	}
	target := ReviewItem{Module: r.Module, Rule: o.Rule, Region: r.Region, Before: o.Before, After: o.After}
	return target.action(module, environment, bound)
}

// The suite can bind the HTTP environment outside this operation. An
// authenticated managed caller cannot change the environment in a follow-up.
func invocationEnvironment(ctx context.Context, bound, explicit string) (string, bool, error) {
	caller, ok := operator.CallerFrom(ctx)
	if ok && caller.Managed {
		if caller.Environment == "" || (bound != "" && caller.Environment != bound) || (explicit != "" && caller.Environment != explicit) {
			return "", false, operator.ErrDenied
		}
		return caller.Environment, true, nil
	}
	if bound != "" {
		return bound, true, nil
	}
	return explicit, false, nil
}

// A missing optional default profile is only legal in standalone mode. Adding
// --environment default there would turn a valid command into a config error.
func (q Query) implicitDefault() bool {
	return q.Environment == "default" && !q.Layout.Managed() && q.Profile == nil
}

// Multiple matches in a single source cannot be disambiguated by recency.
// Do not merge them across batches or independently choose a replacement.
func (q Query) selectObject(ctx context.Context, r *Report) bool {
	if q.SubjectKey == "" {
		return true
	}
	var match []Item
	for i, item := range r.Items {
		if !q.MatchesReview(ctx, item) {
			continue
		}
		if match != nil || !item.identified() {
			return false
		}
		match = r.Items[i : i+1]
	}
	r.Items = match
	return true
}
