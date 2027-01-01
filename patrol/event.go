package patrol

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Correlation is producer-verified, private metadata. Stable identifies the
// object independently of a display name. Endpoint is for a local, authorized
// join only. The raw values must never appear in a wire document.
type Correlation struct {
	Stable, Device, Object, Site string
	Endpoint, Uplink             string
	UplinkEvidence               []string
	Previous                     time.Time
	Recorded                     bool
	Unverified                   bool
}

// Event is a projection over retained evidence, not a second mutable history.
// A repeated reference identifies the same rule and object, not an outage.
// A missing event can never establish that a service has recovered.
type Event struct {
	Ref        string    `json:"ref"`
	Priority   string    `json:"priority"`
	State      string    `json:"state"`
	Basis      string    `json:"basis"`
	ObservedAt time.Time `json:"observed_at,omitzero"`
	Previous   time.Time `json:"previous_at,omitzero"`
	Related    []Related `json:"related,omitempty"`
}

// Related counts original findings, not users, devices or root causes.
type Related struct {
	Ref      string   `json:"ref"`
	By       string   `json:"by"`
	Findings int      `json:"findings"`
	Evidence []string `json:"evidence,omitempty"`
}

func eventRef(prefix string, parts ...string) string {
	data, _ := json.Marshal(parts)
	digest := sha256.Sum256(data)
	return fmt.Sprintf("%s_%x", prefix, digest[:16])
}

func validEventRef(s string) bool {
	return len(s) == 34 && (strings.HasPrefix(s, "e_") || strings.HasPrefix(s, "g_")) && strings.Trim(s[2:], "0123456789abcdef") == ""
}

func (e *Event) matches(ref string) bool {
	return e != nil && (e.Ref == ref || slices.ContainsFunc(e.Related, func(g Related) bool { return g.Ref == ref }))
}

func urgency(i Item) int {
	if i.Event == nil {
		return 2
	}
	switch i.Event.Priority {
	case "P1":
		return 1
	case "P2":
		return 2
	default:
		return 3
	}
}

func eventStatus(i Item, current bool) (state, priority string) {
	switch {
	case !current || i.Status == "unknown":
		return "unverified", "P3"
	case i.Status == "pass" && i.Change == "resolved":
		return "rule_passed", "P3"
	case i.Status != "fail" || i.Confirmation == "needs_verification":
		return "needs_verification", "P3"
	case i.Impact > 0 && (i.Severity == "critical" || i.Severity == "high" && (i.Change == "worse" || i.Change == "new")):
		return "observed", "P1"
	default:
		return "observed", "P2"
	}
}

type groupKey struct{ by, identity string }

// Correlate inside the full authorized projection before any user filter or
// pagination. Each interval is anchored to the first observation so a chain
// of overlapping observations cannot bridge two unrelated time windows.
func prepareEvents(env string, now time.Time, report *Report) {
	if report.Module != "wireless" {
		return
	}
	groups := make(map[groupKey][]*Item)
	for j := range report.Items {
		item := &report.Items[j]
		link := item.Correlation
		if link == nil || env == "" || item.Rule == "" || link.Stable == "" {
			continue
		}
		e := &Event{Ref: eventRef("e", env, report.Module, item.Region, item.Rule, link.Stable), Basis: "preview", ObservedAt: item.ObservedAt}
		item.Event = e
		if link.Recorded {
			e.Basis = "saved"
		}
		current := !link.Unverified && !item.Unobserved && len(item.Gaps) == 0 && len(item.Evidence) > 0 &&
			!item.ObservedAt.IsZero() && !item.ObservedAt.After(now) && !evidenceInterrupted(report.Gaps)
		if current && report.Comparable && item.Change != "incomparable" && link.Previous.Before(item.ObservedAt) {
			e.Previous = link.Previous
		}
		if item.Status == "pass" && e.Previous.IsZero() {
			current = false
		}
		e.State, e.Priority = eventStatus(*item, current)
		if !current || item.Status != "fail" {
			continue
		}
		for _, key := range []groupKey{{"device", link.Device}, {"object", link.Object}, {"site", link.Site}, {"uplink", link.Uplink}} {
			if key.identity == "" || key.by == "uplink" && len(link.UplinkEvidence) == 0 {
				continue
			}
			groups[key] = append(groups[key], item)
		}
	}
	linkWindows(env, report, groups)
}

func linkWindows(env string, report *Report, groups map[groupKey][]*Item) {
	for key, items := range groups {
		if len(items) < 2 {
			continue
		}
		slices.SortFunc(items, func(a, b *Item) int {
			return cmp.Or(a.ObservedAt.Compare(b.ObservedAt), cmp.Compare(a.Event.Ref, b.Event.Ref))
		})
		for len(items) > 1 {
			end := 1
			for end < len(items) && items[end].ObservedAt.Sub(items[0].ObservedAt) <= 5*time.Minute {
				end++
			}
			if end > 1 {
				linkGroup(env, report, key, items[:end])
			}
			items = items[end:]
		}
	}
	for i := range report.Items {
		if e := report.Items[i].Event; e != nil {
			slices.SortFunc(e.Related, func(a, b Related) int { return cmp.Compare(a.By, b.By) })
		}
	}
}

func evidenceInterrupted(gaps []string) bool {
	for _, g := range gaps {
		switch g {
		case "latest_incomplete", "last_round_incomplete", "stale_evidence", "future_evidence", "invalid_receipt", "partial_inventory", "scope_changed", "invalid_evidence_time", "observation_unverified":
			return true
		}
	}
	return false
}

func linkGroup(env string, r *Report, key groupKey, items []*Item) {
	// Hash only already-authorized event references. In particular avoid
	// exposing a reversible dictionary hash of a site or interface name.
	parts := []string{env, r.Module, r.After, key.by}
	for _, item := range items {
		parts = append(parts, item.Event.Ref)
	}
	ref := eventRef("g", parts...)
	for _, item := range items {
		g := Related{Ref: ref, By: key.by, Findings: len(items)}
		if key.by == "uplink" {
			g.Evidence = slices.Clone(item.Correlation.UplinkEvidence)
		}
		item.Event.Related = append(item.Event.Related, g)
	}
}

func renderEvent(b *strings.Builder, e *Event, detail bool) {
	if e == nil {
		return
	}
	fmt.Fprintf(b, " · %s", e.Priority)
	if detail {
		fmt.Fprintf(b, " · 事件 %s", e.Ref)
	}
	for _, g := range e.Related {
		label := map[string]string{"device": "同设备", "object": "同对象", "site": "同站点", "uplink": "同上联"}[g.By]
		fmt.Fprintf(b, " · %s %d 条", label, g.Findings)
		if detail {
			fmt.Fprintf(b, " %s", g.Ref)
		}
	}
}

// Use the same tie-breaker for aliases and redacted subject labels.
func (e *Event) reference() string {
	if e == nil {
		return ""
	}
	return e.Ref
}

func (o Options) validEvent(module string) bool {
	return validEventRef(o.Event) && (module == "wireless" || module == "netops" && (o.Module == "" || o.Module == "wireless"))
}
