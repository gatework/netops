package assess

import (
	"cmp"
	"slices"
	"time"
)

// Proof identifies an additional observation on the same device required
// to establish an outcome. Each dimension has its own clock.
type Proof struct {
	Dimension     string    `json:"dimension"`
	ObservationID string    `json:"observation_id,omitempty"`
	ObservedAt    time.Time `json:"observed_at,omitzero"`
	Quality       string    `json:"quality"`
}

// Observation is one rule outcome on a particular object under a frozen policy.
// Use Subject.ObjectKey for nested objects. Do not use a rendered finding as identity.
type Observation struct {
	DeviceKey     string    `json:"device_key"`
	Rule          string    `json:"rule"`
	Subject       string    `json:"subject"`
	Policy        string    `json:"policy"`
	Status        string    `json:"status"`
	Severity      string    `json:"severity"`
	ObservationID string    `json:"observation_id,omitempty"`
	ObservedAt    time.Time `json:"observed_at"`
	// SupportingAt is the observation clock of a required second dimension.
	SupportingAt time.Time `json:"supporting_at,omitzero"`
	// Evidence binds dependencies beyond the primary and legacy secondary clocks.
	Evidence []Proof `json:"evidence,omitempty"`
}

// Transition compares two positive observations. A missing object is not a pass.
type Transition struct {
	State  string       `json:"state"`
	Reason string       `json:"reason,omitempty"`
	Before *Observation `json:"before,omitempty"`
	After  *Observation `json:"after,omitempty"`
}

type objectKey struct{ device, rule, subject string }
type pair struct {
	before, after *Observation
	ambiguous     bool
}

// Compare reports new, persistent, resolved and incomparable findings.
// It omits unchanged passes. Duplicates in either batch are ambiguous.
func Compare(before, after []Observation) []Transition {
	// The result owns its observations. Clone each batch once instead of
	// allocating a separate object for every individual observation.
	pairs := make(map[objectKey]pair, max(len(before), len(after)))
	for i, batch := range [][]Observation{slices.Clone(before), slices.Clone(after)} {
		for j := range batch {
			row := &batch[j]
			row.Evidence = slices.Clone(row.Evidence)
			k := objectKey{row.DeviceKey, row.Rule, row.Subject}
			p := pairs[k]
			side := &p.before
			if i == 1 {
				side = &p.after
			}
			if *side != nil {
				p.ambiguous = true
			} else {
				*side = row
			}
			pairs[k] = p
		}
	}
	out := []Transition{}
	for _, p := range pairs {
		if t := p.compare(); t.State != "" {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b Transition) int {
		x, y := cmp.Or(a.Before, a.After), cmp.Or(b.Before, b.After)
		return cmp.Or(cmp.Compare(x.DeviceKey, y.DeviceKey), cmp.Compare(x.Rule, y.Rule), cmp.Compare(x.Subject, y.Subject))
	})
	return out
}

// ComparePair evaluates one already joined, unique pair. A nil side means
// the object was unobserved. The result borrows the supplied observations.
func ComparePair(before, after *Observation) Transition {
	return pair{before: before, after: after}.compare()
}

func (p pair) compare() Transition {
	a, b := p.before, p.after
	t := Transition{Before: a, After: b, State: "incomparable"}
	switch {
	case p.ambiguous:
		t.Reason = "duplicate_outcome"
	case a == nil || b == nil:
		t.Reason = "object_unobserved"
	case a.DeviceKey == "" || a.Rule == "" || a.Subject == "":
		t.Reason = "missing_identity"
	case a.DeviceKey != b.DeviceKey || a.Rule != b.Rule || a.Subject != b.Subject:
		t.Reason = "identity_changed"
	case a.Policy == "" || b.Policy == "":
		t.Reason = "missing_policy"
	case a.Policy != b.Policy:
		t.Reason = "policy_changed"
	case a.ObservedAt.IsZero() || !b.ObservedAt.After(a.ObservedAt):
		t.Reason = "not_newer"
	case (!a.SupportingAt.IsZero() || !b.SupportingAt.IsZero()) && (a.SupportingAt.IsZero() || !b.SupportingAt.After(a.SupportingAt)):
		t.Reason = "support_not_newer"
	case !proofsAdvance(a.Evidence, b.Evidence):
		t.Reason = "evidence_not_advanced"
	case a.Status == "pass" && b.Status == "pass":
		t.State = ""
	case a.Status == "pass" && b.Status == "fail":
		t.State = "new"
	case a.Status == "fail" && b.Status == "fail":
		t.State = "persistent"
	case a.Status == "fail" && b.Status == "pass":
		t.State = "resolved"
	default:
		t.Reason = "not_assessed"
	}
	return t
}

// ObjectKey identifies the path below the device, whose stable key is stored
// separately. A finding on the device itself uses the supplied root key.
func (s Subject) ObjectKey(root string) string {
	if len(s.parts) < 2 {
		return root
	}
	text, _ := (Subject{parts: s.parts[1:]}).MarshalText()
	return string(text)
}

// Current interprets a historical transition for automatic closure at now.
// A prior failure can be old. Every observation proving recovery, including
// a second required dimension, must still be fresh under the current policy.
// A zero clock or non-positive validity interval cannot authorize closure.
func (t Transition) Current(now time.Time, maxAge time.Duration) Transition {
	if t.State != "resolved" {
		return t
	}
	if t.After == nil || t.After.Status != "pass" || t.After.ObservedAt.IsZero() || now.IsZero() || maxAge <= 0 {
		t.State, t.Reason = "incomparable", "missing_freshness"
		return t
	}
	clocks := []time.Time{t.After.ObservedAt, t.After.SupportingAt}
	for _, proof := range t.After.Evidence {
		if !proof.complete() {
			t.State, t.Reason = "incomparable", "missing_freshness"
			return t
		}
		clocks = append(clocks, proof.ObservedAt)
	}
	for _, at := range clocks {
		switch {
		case at.IsZero():
			continue
		case at.After(now):
			t.State, t.Reason = "incomparable", "future_evidence"
			return t
		case now.Sub(at) > maxAge:
			t.State, t.Reason = "incomparable", "stale_evidence"
			return t
		}
	}
	return t
}

func (p Proof) complete() bool {
	return p.Quality == "complete" && p.Dimension != "" && p.ObservationID != "" && !p.ObservedAt.IsZero()
}

// Require the same unique dimensions and a newer observation in every
// dimension. The order of proof rows is immaterial.
func proofsAdvance(before, after []Proof) bool {
	if len(before) != len(after) {
		return false
	}
	if len(before) == 0 {
		return true
	}
	prior := make(map[string]Proof, len(before))
	for _, p := range before {
		if !p.complete() || prior[p.Dimension].Dimension != "" {
			return false
		}
		prior[p.Dimension] = p
	}
	for _, p := range after {
		old, ok := prior[p.Dimension]
		if !ok || !p.complete() || old.ObservationID == p.ObservationID || !p.ObservedAt.After(old.ObservedAt) {
			return false
		}
		delete(prior, p.Dimension)
	}
	return true
}
