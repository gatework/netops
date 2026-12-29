package config

import (
	"context"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/parse"
)

type versionKey struct{}

// WithVersionDialect binds a pure platform resolver at the application boundary.
// The store never imports drivers. Missing profiles compare the original bytes.
func WithVersionDialect(ctx context.Context, resolve func(string) Dialect) context.Context {
	return context.WithValue(ctx, versionKey{}, resolve)
}

// VersionDigest returns both the comparison value and the version of its rules.
// An unsupported dialect or a parse limit must never merge different raw bodies.
func VersionDigest(ctx context.Context, platform, text string) (evidence.Digest, string) {
	if resolve, ok := ctx.Value(versionKey{}).(func(string) Dialect); ok && resolve != nil {
		if d := resolve(platform); d.Name != "" {
			doc, err := Parse(ctx, text, d, parse.Limits{})
			if err == nil && len(doc.normalized) > 0 {
				return doc.Digest(), d.Name + "-v1"
			}
		}
	}
	return evidence.DigestString(text), "raw-v1"
}
