package assess

import (
	"cmp"
	"slices"
	"time"
)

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
	case a.Policy == "" || b.Policy == "":
		t.Reason = "missing_policy"
	case a.Policy != b.Policy:
		t.Reason = "policy_changed"
	case a.ObservedAt.IsZero() || !b.ObservedAt.After(a.ObservedAt):
		t.Reason = "not_newer"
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
