package cache

import (
	"time"

	"github.com/gatework/netops/v2/evidence"
)

// Window explains a decision without changing observation or attempt time.
type Window struct {
	Dimension   evidence.Dimension `json:"dimension"`
	ObservedAt  time.Time          `json:"observed_at,omitzero"`
	Age         string             `json:"age,omitempty"`
	TTL         string             `json:"ttl"`
	ExpiresAt   time.Time          `json:"expires_at,omitzero"`
	LastAttempt time.Time          `json:"last_attempt,omitzero"`
	LastSuccess time.Time          `json:"last_success,omitzero"`
	Reason      string             `json:"refresh_reason"`
	NextRetry   time.Time          `json:"next_retry_at,omitzero"`
}

// Window reports original sample time, independently of later read or replay.
func (p Policy) Window(now time.Time, dim evidence.Dimension, at time.Time, st Status) Window {
	ttl := p.TTLOf(dim)
	w := Window{Dimension: dim, ObservedAt: at, TTL: ttl.String(), LastAttempt: st.LastAttempt, LastSuccess: st.LastSuccess}
	if !at.IsZero() && !at.After(now) {
		w.Age = now.Sub(at).String()
		w.ExpiresAt = at.Add(ttl)
		if w.LastSuccess.IsZero() {
			w.LastSuccess = at
		}
	}
	switch {
	case at.IsZero():
		w.Reason = "missing"
	case at.After(now):
		w.Reason = "time_unverified"
	case now.Sub(at) > ttl:
		w.Reason = "expired"
	default:
		w.Reason = "fresh"
	}
	w.NextRetry = p.RetryAt(now, st)
	return w
}
