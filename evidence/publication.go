package evidence

import (
	"context"
	"sync"
)

type publicationObserverKey struct{}

// ObservePublications adds an observer without displacing parent observers.
// Reports for concurrent publications can arrive concurrently.
func ObservePublications(ctx context.Context, report func(module, field, id string)) context.Context {
	if report == nil {
		return ctx
	}
	if parent, ok := ctx.Value(publicationObserverKey{}).(func(string, string, string)); ok && parent != nil {
		next := report
		report = func(module, field, id string) {
			next(module, field, id)
			parent(module, field, id)
		}
	}
	return context.WithValue(ctx, publicationObserverKey{}, report)
}

// Published delivers the identifier used by the provider's public result.
// Call it only after the evidence transaction commits.
func Published(ctx context.Context, module, field, id string) {
	if report, ok := ctx.Value(publicationObserverKey{}).(func(string, string, string)); ok && report != nil {
		report(module, field, id)
	}
}

// TrackCollection returns the single committed collection for a producer.
// Repeated notifications of the same commit are harmless. The returned
// function reports an empty ID if publication was missing or ambiguous.
func TrackCollection(ctx context.Context, module string) (context.Context, func() string) {
	return TrackPublication(ctx, module, "collection_id")
}

// TrackPublication tracks one unambiguous committed identifier for a field.
// Use it for producer-specific receipts alongside the shared collection ID.
func TrackPublication(ctx context.Context, module, key string) (context.Context, func() string) {
	var mu sync.Mutex
	var id string
	var ambiguous bool
	ctx = ObservePublications(ctx, func(mod, field, value string) {
		if mod != module || field != key || key == "" || value == "" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if id != "" && id != value {
			ambiguous = true
		}
		id = value
	})
	return ctx, func() string {
		mu.Lock()
		defer mu.Unlock()
		if ambiguous {
			return ""
		}
		return id
	}
}
