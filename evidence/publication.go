package evidence

import "context"

type publicationObserverKey struct{}

// ObservePublications reports references to evidence committed under ctx.
func ObservePublications(ctx context.Context, report func(module, field, id string)) context.Context {
	return context.WithValue(ctx, publicationObserverKey{}, report)
}

// Published delivers the identifier used by the provider's public result.
// Call it only after the evidence transaction commits.
func Published(ctx context.Context, module, field, id string) {
	if report, ok := ctx.Value(publicationObserverKey{}).(func(string, string, string)); ok && report != nil {
		report(module, field, id)
	}
}
