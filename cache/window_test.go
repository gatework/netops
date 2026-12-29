package cache_test

import (
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/failure"
)

func TestWindowPreservesSampleAndAttempt(t *testing.T) {
	t.Parallel()
	p := policy(cache.ModeAuto)
	at := now.Add(-5 * time.Minute)
	st := cache.Status{LastAttempt: now.Add(-time.Minute), LastSuccess: at, Failure: failure.CodeCancelled}
	w := p.Window(now, "clients", at, st)
	if w.Reason != "fresh" || w.Age != "5m0s" || !w.ExpiresAt.Equal(now) || !w.NextRetry.Equal(now.Add(time.Minute)) || !w.LastSuccess.Equal(at) {
		t.Fatal(w)
	}
	if w = p.Window(now.Add(time.Minute), "clients", at, st); w.Reason != "expired" || !w.NextRetry.IsZero() {
		t.Fatal(w)
	}
	if w = p.Window(now, "clients", time.Time{}, cache.Status{}); w.Reason != "missing" || !w.ExpiresAt.IsZero() {
		t.Fatal(w)
	}
	if w = p.Window(now, "clients", now.Add(time.Second), cache.Status{}); w.Reason != "time_unverified" || w.Age != "" {
		t.Fatal(w)
	}
}
