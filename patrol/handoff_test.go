package patrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/operator"
)

func handoffLayout(t *testing.T) bootstrap.Env {
	t.Helper()
	l := bootstrap.Env{Home: t.TempDir(), Environ: map[string]string{}}
	dir := filepath.Join(l.ConfigDir(), "environments")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "default.yml"), []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return l
}

func handoffCaller(t *testing.T, actor, module string) context.Context {
	t.Helper()
	caller, err := operator.ScopeCaller(operator.Caller{
		Actor: actor, Environment: "default", PolicyDigest: "v1", TokenID: actor, Managed: true,
	}, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	ctx := operator.WithCaller(t.Context(), caller)
	return WithAccess(ctx, func(ctx context.Context, m string) (context.Context, bool) { return ctx, module == m })
}

func handoffSource(_ context.Context, q Query) (Report, error) {
	if q.Before != "native-a" || q.After != "native-b" {
		return Report{}, operator.ErrArguments
	}
	region := ""
	if q.Module == "fabric" {
		region = "west"
	}
	return Report{
		Before: q.Before, After: q.After, Checked: 2, Comparable: true, ObservedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Items: []Item{
			{Identity: "private-a", Region: region, Rule: "delta", Subject: "shared", Status: "difference", Severity: "medium", Layer: "runtime"},
			{Identity: "private-b", Region: region, Rule: "delta", Subject: "shared", Status: "fail", Change: "new", Severity: "high", Layer: "runtime"},
		},
	}, nil
}

func TestPatrolReviewSixDomains(t *testing.T) {
	t.Parallel()
	for _, domain := range []string{"swtele", "wireless", "baseline", "bam", "firemon", "fabric"} {
		t.Run(domain, func(t *testing.T) {
			t.Parallel()
			layout := handoffLayout(t)
			ctx := handoffCaller(t, "alice", domain)
			sources := []Provider{{domain, handoffSource}}
			opts := Options{Module: domain, Before: "native-a", After: "native-b", Limit: 1}
			var first string
			for _, module := range []string{domain, "netops"} {
				page, err := run(ctx, module, sources, layout, opts, runMode{assistant: true, handoff: true})
				if err != nil || page.Total != 2 || page.Failures != 1 || page.Differences != 1 || page.status() != "findings" {
					t.Fatal(page, err)
				}
				actions := page.document(ctx, module, false)["next_actions"].([]object)
				if len(actions) != 1 || actions[0]["operation"] != module+".review" {
					t.Fatal(actions)
				}
				args := actions[0]["arguments"].(object)
				key := args["subject_key"].(string)
				if first != "" && first != key || (args["region"] == "west") != (domain == "fabric") ||
					(args["module"] == domain) != (module == "netops") || args["environment"] != "default" ||
					args["rule"] != "delta" || args["before"] != opts.Before || args["after"] != opts.After {
					t.Fatal(args)
				}
				first = key
				reviewOp := reviewOperation(module, sources, nil, "")
				if err := operator.InputValidator(reviewOp.InputSchema)(args); err != nil {
					t.Fatal(err)
				}
				reply := replayReview(ctx, t, sources, module, args, layout)
				if reply.Matched != 1 || reply.Items[0].Historical != "fail" || reply.Items[0].SubjectKey != key || reply.Pending != 1 {
					t.Fatal(reply)
				}
				if _, ok := page.followUp(module, true)[0]["arguments"].(object)["environment"]; ok {
					t.Fatal("environment supplied to bound action")
				}
				raw, err := json.Marshal(page.document(ctx, module, false))
				if err != nil || bytes.Contains(raw, []byte("private-")) {
					t.Fatal("private identity in document")
				}
				next := opts
				next.Cursor = page.NextCursor
				second, err := run(ctx, module, sources, layout, next, runMode{assistant: true, handoff: true})
				if err != nil || second.followUp(module, false)[0]["arguments"].(object)["subject_key"] == key {
					t.Fatal("action must follow the visible page", err)
				}
			}
		})
	}
}

func replayReview(ctx context.Context, t *testing.T, providers []Provider, module string, args object, layout bootstrap.Env) ReviewPage {
	t.Helper()
	var opts reviewOptions
	raw, err := json.Marshal(args)
	if err != nil || json.Unmarshal(raw, &opts) != nil || !opts.validReview(module, providers, nil) {
		t.Fatal("invalid continuation")
	}
	res, err := review(ctx, module, providers, nil, layout, opts, true)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestHandoffReauthorizesWithoutAutomaticReselection(t *testing.T) {
	t.Parallel()
	layout := handoffLayout(t)
	ctx := handoffCaller(t, "alice", "fabric")
	opts := Options{Module: "fabric", Before: "native-a", After: "native-b"}
	var calls int
	sources := []Provider{{"fabric", func(ctx context.Context, q Query) (Report, error) {
		calls++
		return handoffSource(ctx, q)
	}}}
	page, err := run(ctx, "netops", sources, layout, opts, runMode{assistant: true, handoff: true})
	if err != nil {
		t.Fatal(err)
	}
	args := page.followUp("netops", false)[0]["arguments"].(object)
	key := args["subject_key"].(string)
	opts.Rule, opts.Region = "delta", "west"
	request := reviewOptions{Options: opts, SubjectKey: key}
	denied := handoffCaller(t, "bob", "other")
	if _, err = review(denied, "netops", sources, nil, layout, request, true); !errors.Is(err, operator.ErrDenied) || calls != 1 {
		t.Fatal("original key bypassed authorization", err, calls)
	}
	bob := handoffCaller(t, "bob", "fabric")
	miss := replayReview(bob, t, sources, "netops", args, layout)
	doc := miss.document(bob, "netops", request, false)
	if calls != 2 || miss.status() != "partial" || miss.Matched != 0 || len(doc["next_actions"].([]object)) != 0 {
		t.Fatal("changed caller implicitly selected a replacement", miss, calls)
	}
	hint := doc["issues"].([]object)[0]["manual_reselection"].(object)
	selection := hint["arguments"].(object)
	expected := maps.Clone(args)
	delete(expected, "subject_key")
	if hint["operation"] != "netops.review" || !maps.Equal(expected, selection) {
		t.Fatal("manual reselection lost constraints", hint)
	}
	explicit := replayReview(bob, t, sources, "netops", selection, layout)
	if calls != 3 || explicit.Matched != 2 || explicit.Items[0].SubjectKey == key {
		t.Fatal("manual candidate list not scoped to recipient", explicit)
	}
	var out strings.Builder
	if err := miss.render(&out, "netops", request); err != nil || !strings.Contains(out.String(), "手动重选  netops review --environment default --module fabric --fabric west --before native-a --after native-b --rule delta") {
		t.Fatal(out.String(), err)
	}
}

func TestPatrolPinnedAndRollingActions(t *testing.T) {
	t.Parallel()
	q, save := regularEvidence(t)
	save("fabric.runtime", "runtime-a", 10)
	save("fabric.fast", "fast-a", 9)
	save("fabric.runtime", "runtime-b", 6)
	save("fabric.fast", "fast-b", 4)
	save("", "manual", 1)
	var reads int
	source := func(_ context.Context, selected Query) (Report, error) {
		reads++
		return Report{Module: "fabric", Before: selected.Before, After: selected.After, Checked: 1, Comparable: true, ObservedAt: selected.AfterRound.At,
			Items: []Item{{Identity: "secret", Subject: "switch", Rule: "leaf", Region: "zone 1", Layer: "runtime", Dimensions: []string{"member"}, Status: "fail", Change: "new"}}}, nil
	}
	ctx := t.Context()
	r, err := inspect(ctx, source, q, true)
	if err != nil || reads != 1 || r.Before != "runtime-a" || r.After != "runtime-b" || len(r.newer) != 1 || r.newer[0].Job != "fabric.fast" {
		t.Fatal("patrol changed its default pair", r, err)
	}
	p := Page{Environment: q.Environment}
	p.Items = include(&p, r, Options{}, nil)
	doc := p.document(ctx, "netops", false)
	actions := doc["next_actions"].([]object)
	if p.status() != "findings" || p.Changes != 1 || p.Failures != 1 || len(actions) != 2 || doc["issues"].([]map[string]string)[0]["code"] != "newer_cadence_available" {
		t.Fatal("newer cadence changed verdict", doc)
	}
	fixed, latest := actions[0]["arguments"].(object), actions[1]["arguments"].(object)
	if fixed["before"] != "runtime-a" || fixed["after"] != "runtime-b" || latest["before"] != nil || latest["after"] != nil ||
		fixed["subject_key"] != latest["subject_key"] || latest["region"] != "zone 1" || latest["rule"] != "leaf" {
		t.Fatal("lost original pins or rolling scope", actions)
	}
	var out strings.Builder
	if err := p.render(&out, Options{}, launcher{"netops", []string{"netops"}}); err != nil || !strings.Contains(out.String(), "fabric.fast 有更新") ||
		!strings.Contains(out.String(), "--fabric 'zone 1' --before runtime-a --after runtime-b --rule leaf --subject-key") ||
		strings.Count(out.String(), "--subject-key") != 2 {
		t.Fatal(out.String(), err)
	}
	save("fabric.runtime", "runtime-c", 2)
	q.SubjectKey = fixed["subject_key"].(string)
	q.Before, q.After = fixed["before"].(string), fixed["after"].(string)
	if _, rows, err := readReview(ctx, q, source); err != nil || len(rows) != 1 || rows[0].After != "runtime-b" {
		t.Fatal("replayed a newer batch", rows, err)
	}
	q.Before, q.After = "", ""
	if _, rows, err := readReview(ctx, q, source); err != nil || len(rows) != 1 || rows[0].After != "runtime-c" {
		t.Fatal("rolling view missed later evidence", rows, err)
	}
	p.Items[0].Dimensions = []string{"other"}
	if len(p.followUp("netops", false)) != 1 {
		t.Fatal("suggested unobserved dimension")
	}
	restricted := operator.Operation{}.WithDeviceAuthorization(ctx, func(string, device.Device) bool { return false })
	if _, _, newer := scheduled(restricted, q, true); len(newer) != 0 {
		t.Fatal("restricted caller observed later rounds")
	}
}

func TestPatrolIneligibleAndAmbiguous(t *testing.T) {
	t.Parallel()
	item := Item{Subject: "shared", Identity: "a", Rule: "clock", Status: "fail", Layer: "runtime"}
	q := Query{Module: "swtele", Environment: "default", Before: "a", After: "b"}
	r := Report{Module: q.Module, Before: "a", After: "b", Comparable: true, Items: []Item{item, item,
		{Subject: "shared", Rule: "clock", Status: "fail"},
		{Subject: "shared", Rule: "clock", Status: "fail", Identity: " "},
		{Identity: "e", Rule: "clock", Status: "fail"},
		{Identity: "e", Rule: "clock", Status: "unknown", Gaps: []string{"ambiguous_observation"}},
		{Identity: "b", Rule: "clock", Status: "pass"},
		{Identity: "c", Rule: "clock", Status: "unknown"},
		{Identity: "d", Rule: "clock", Unobserved: true, Status: "fail"},
	}}
	ctx := t.Context()
	r.prepareReview(ctx, q)
	p := Page{Reports: []Report{r}, Items: r.Items}
	if len(p.followUp(q.Module, false)) != 0 || slices.ContainsFunc(r.Items, func(i Item) bool { return i.reviewKey != "" }) {
		t.Fatal("ambiguous or unverified issue got an action")
	}
	q.SubjectKey = subjectKey(ctx, q, item)
	var page ReviewPage
	err := readSource(ctx, &page, q, func(context.Context, Query) (Report, error) { return r, nil }, reviewOptions{SubjectKey: q.SubjectKey}, false)
	if err != nil || len(page.Items) != 0 || !slices.Contains(page.Reports[0].Gaps, "ambiguous_object") || page.status() != "partial" {
		t.Fatal("accepted ambiguous object", page, err)
	}
}

func TestReviewActionsHonorTransportBinding(t *testing.T) {
	layout := handoffLayout(t)
	t.Setenv("HOME", layout.Home)
	t.Setenv("GATEWORK_CONFIG_HOME", layout.ConfigDir())
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	for _, name := range []string{"GATEWORK_HOME", "GATEWORK_ENVIRONMENT", "NETOPS_CONFIG", "FABRIC_CONFIG"} {
		t.Setenv(name, "")
	}
	sources := []Provider{{"fabric", handoffSource}}
	for _, entry := range []string{"netops", "fabric"} {
		for _, managed := range []bool{false, true} {
			caller := func(actor string) context.Context {
				c := handoffCaller(t, actor, "fabric")
				who, _ := operator.CallerFrom(c)
				who.Managed = managed
				return operator.WithCaller(c, who)
			}
			o := OverviewOperation(sources)
			args := object{"environment": "default", "before": "native-a", "after": "native-b"}
			if entry == "netops" {
				args["module"] = "fabric"
			}
			if entry != "netops" {
				legacy := Bind(nil, entry, handoffSource)
				doc, err := legacy[0].Invoke(caller("alice"), args)
				actions, ok := doc["next_actions"].([]any)
				if err != nil || !ok || actions == nil || len(actions) != 0 {
					t.Fatal("Bind changed its native next_actions", err, doc["next_actions"])
				}
				o = BindWithReview(legacy, entry, handoffSource)[0]
			}
			doc, err := o.Invoke(caller("alice"), args)
			if err != nil {
				t.Fatal(err)
			}
			actions := doc["next_actions"].([]object)
			if len(actions) != 2 {
				t.Fatal(actions)
			}
			next := actions[0]["arguments"].(object)
			if _, supplied := next["environment"]; supplied == managed {
				t.Fatal("environment binding", managed, next)
			}
			check := reviewOperation(entry, sources, nil, "")
			replayed, err := check.Invoke(caller("alice"), next)
			if err != nil || replayed["result"].(ReviewPage).Matched != 1 {
				t.Fatal(err, replayed)
			}
			miss, err := check.Invoke(caller("bob"), next)
			if err != nil {
				t.Fatal(err)
			}
			manual := miss["issues"].([]object)[0]["manual_reselection"].(object)["arguments"].(object)
			if _, supplied := manual["environment"]; supplied == managed {
				t.Fatal("manual binding", managed, manual)
			}
			if managed {
				next["environment"] = "other"
				if _, err := check.Invoke(caller("alice"), next); !errors.Is(err, operator.ErrDenied) {
					t.Fatal("changed environment", err)
				}
			}
		}
	}
}

func TestImplicitDefaultPatrolReviewCLI(t *testing.T) {
	t.Parallel()
	l := bootstrap.Env{Home: t.TempDir(), Environ: map[string]string{}}
	c := Command("swtele", handoffSource, l)
	c.SetArgs([]string{"--before", "native-a", "--after", "native-b"})
	var text strings.Builder
	c.SetOut(&text)
	c.SilenceErrors, c.SilenceUsage = true, true
	if _, ok := ExitCode(c.ExecuteContext(t.Context())); !ok {
		t.Fatal("missing original findings outcome")
	}
	_, cmd, ok := strings.Cut(text.String(), "swtele review ")
	if !ok || strings.Contains(cmd, "--environment") || !strings.Contains(cmd, "--subject-key") {
		t.Fatal("cannot replay implicit profile", text.String())
	}
	check := ReviewCommand("swtele", handoffSource, l)
	cmd, _, _ = strings.Cut(cmd, "\n")
	check.SetArgs(strings.Fields(cmd))
	text.Reset()
	check.SetOut(&text)
	check.SilenceErrors, check.SilenceUsage = true, true
	err := check.ExecuteContext(t.Context())
	if _, ok := ExitCode(err); !ok || !strings.Contains(text.String(), "命中 1") {
		t.Fatal("generated review command was not usable", err, text.String())
	}
}

func TestPatrolOnlyConfirmedLaterReceipts(t *testing.T) {
	t.Parallel()
	q, save := regularEvidence(t)
	save("fabric.runtime", "recent", 2)
	save("fabric.fast", "a", 10)
	save("fabric.fast", "b", 5)
	save("fabric.running_config", "old", 20)
	ctx := t.Context()
	pair, gaps, newer := scheduled(ctx, q, true)
	if pair.Before != "a" || pair.After != "b" || len(gaps) != 0 || len(newer) != 1 || newer[0].Job != "fabric.runtime" {
		t.Fatal("single newer observation changed patrol selection", pair.Before, pair.After, gaps, newer)
	}
	scope := ScheduleScope(q.Environment, q.Module, q.Profile.Collect.Modules[q.Module].Schedule)
	unavailable := Round{Job: "fabric.running_config", Environment: q.Environment, Scope: string(scope), At: q.Now.Add(-time.Minute), Finished: q.Now.Add(-time.Second), State: "completed", Collection: "rotated", Coverage: "unknown"}
	if err := Record(ctx, q.Layout.Paths(q.Environment).Jobs(), unavailable); err != nil {
		t.Fatal(err)
	}
	pair, gaps, newer = scheduled(ctx, q, true)
	if pair.After != "b" || len(gaps) != 0 || len(newer) != 1 || newer[0].Job != "fabric.runtime" {
		t.Fatal("unverifiable alternative changed patrol or was advertised", gaps, newer)
	}
}

func TestPatrolStopsOnLostOriginalPair(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := Query{Module: "swtele", Environment: "default", Before: "native-a", After: "native-b"}
	r, err := handoffSource(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	q.SubjectKey = subjectKey(ctx, q, r.Items[1])
	r.Before = ""
	var page ReviewPage
	err = readSource(ctx, &page, q, func(context.Context, Query) (Report, error) { return r, nil }, reviewOptions{SubjectKey: q.SubjectKey}, false)
	if err != nil || len(page.Items) != 0 || len(page.Reports) != 1 || !slices.Contains(page.Reports[0].Gaps, "pinned_object_unavailable") {
		t.Fatal("substituted a one-sided observation", page, err)
	}
}

func TestPatrolUnknownKeepsEvidenceAndUnverifiedStatus(t *testing.T) {
	t.Parallel()
	layout := handoffLayout(t)
	ctx := handoffCaller(t, "alice", "fabric")
	read := func(_ context.Context, q Query) (Report, error) {
		item := Item{Subject: "same label", Identity: "real", Status: "unknown", Change: "incomparable", Rule: "peer", Region: "west", Layer: "runtime", Evidence: []string{"ref"}}
		report := Report{Before: q.Before, After: q.After, Comparable: true, ObservedAt: q.Now.Add(-time.Minute), Items: []Item{item}}
		for j, gap := range []string{"ambiguous_observation", "policy_scope_ambiguous", "duplicate_outcome", "missing_identity"} {
			ambiguous := item
			ambiguous.Identity = "ambiguous-" + strconv.Itoa(j)
			ambiguous.Gaps = []string{gap}
			report.Items = append(report.Items, ambiguous)
		}
		item.Identity, item.Evidence = "unknown", []string{"  "}
		report.Items = append(report.Items, item)
		item.Identity, item.Evidence, item.Unobserved = "unobserved", []string{"ref"}, true
		report.Items = append(report.Items, item)
		return report, nil
	}
	providers := []Provider{{"fabric", read}}
	page, err := run(ctx, "netops", providers, layout, Options{Module: "fabric", Before: "a", After: "b"}, runMode{assistant: true, handoff: true})
	if err != nil || page.status() != "partial" || page.Unknown != 7 || page.Failures != 0 || page.Changes != 0 {
		t.Fatal(page, err)
	}
	actions := page.followUp("netops", false)
	if len(actions) != 1 {
		t.Fatal("expected only the unique, evidenced object", actions)
	}
	replay := replayReview(ctx, t, providers, "netops", actions[0]["arguments"].(object), layout)
	if replay.Matched != 1 || replay.CurrentFailures != 0 || replay.Pending != 1 ||
		replay.Items[0].Historical != "unknown" || replay.Items[0].Change != "incomparable" ||
		replay.Items[0].Runtime.Status != "not_verified" || replay.Items[0].Service.Status != "not_verified" ||
		!slices.Equal(replay.Items[0].Runtime.Evidence, []string{"ref"}) {
		t.Fatal("review promoted or lost an unknown observation", replay)
	}
}

func TestPatrolVisibleActionsBoundedAndRanked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := Query{Module: "swtele", Environment: "lab", Before: "a", After: "b"}
	report := Report{Module: q.Module, Before: q.Before, After: q.After, Comparable: true}
	for n := range 14 {
		report.Items = append(report.Items, Item{Identity: strconv.Itoa(n), Subject: "redacted", Rule: "peer", Status: "unknown", Severity: "critical", Evidence: []string{"ref"}})
	}
	report.Items = append(report.Items, Item{Identity: "delta", Rule: "policy", Status: "difference"}, Item{Identity: "alert", Rule: "cpu", Status: "fail", Dimensions: []string{"cpu"}})
	report.newer = []Round{{Job: "swtele.fast", Dimensions: []string{"cpu"}}}
	report.prepareReview(ctx, q)
	page := Page{Environment: q.Environment}
	all := include(&page, report, Options{}, nil)
	first, err := page.paginate(ctx, Options{Limit: 12}, all)
	if err != nil {
		t.Fatal(err)
	}
	fixed, latest, _ := first.reviewLinks("swtele", false)
	if len(fixed) != 10 || len(first.followUp("swtele", false)) != 11 || latest == nil ||
		fixed[0]["arguments"].(object)["rule"] != "cpu" || fixed[1]["arguments"].(object)["rule"] != "policy" ||
		latest["arguments"].(object)["subject_key"] != fixed[0]["arguments"].(object)["subject_key"] {
		t.Fatal("rank or limit changed", fixed, latest)
	}
	seen := map[string]bool{}
	for _, a := range fixed {
		args := a["arguments"].(object)
		key := args["subject_key"].(string)
		if seen[key] || args["before"] != "a" || args["after"] != "b" {
			t.Fatal("duplicate or unpinned action", args)
		}
		seen[key] = true
	}
	var out strings.Builder
	first.renderFollowUp(&out, launcher{"swtele", []string{"swtele"}})
	if strings.Count(out.String(), "--subject-key") != 2 || !strings.Contains(out.String(), "--json") || strings.Contains(out.String(), "--rule policy") {
		t.Fatal("terminal should only print the first subject", out.String())
	}
	second, err := page.paginate(ctx, Options{Limit: 12, Cursor: first.NextCursor}, all)
	if err != nil {
		t.Fatal(err)
	}
	actions := second.followUp("swtele", false)
	if len(actions) != 4 {
		t.Fatal(actions)
	}
	for _, a := range actions {
		if seen[a["arguments"].(object)["subject_key"].(string)] {
			t.Fatal("previous page repeated")
		}
	}
	out.Reset()
	second.renderFollowUp(&out, launcher{"swtele", []string{"swtele"}})
	if strings.Count(out.String(), "--subject-key") != 1 || strings.Contains(out.String(), "核对同一对象的最新观测") {
		t.Fatal("second pin mislabeled as rolling review", out.String())
	}
}
