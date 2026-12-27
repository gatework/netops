package operator

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// Caller carries one invocation's authenticated identity and explicit field
// grants. Key is a scoped pseudonymization key, never a credential or root key.
type Caller struct {
	Actor, TokenID, Environment, PolicyDigest string
	Managed, SensitiveRead                    bool
	Fields                                    map[string]bool
	Key                                       []byte `json:"-" yaml:"-"`
}

type callerKey struct{}

func (c Caller) clone() Caller {
	c.Key = bytes.Clone(c.Key)
	c.Fields = maps.Clone(c.Fields)
	return c
}

// WithCaller binds a snapshot of the authenticated caller to one operation.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c.clone())
}

// CallerFrom returns an independent snapshot. Missing identity conveys no grants.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c.clone(), ok
}

// ScopeCaller derives a key that cannot be reused in another environment,
// principal, policy generation, or transport. Never pass the root to providers.
func ScopeCaller(c Caller, root []byte) (Caller, error) {
	if len(root) != sha256.Size || c.Actor == "" || c.Environment == "" || c.PolicyDigest == "" || c.Managed && c.TokenID == "" {
		return Caller{}, errors.New("operator: incomplete caller or identity key")
	}
	c.Key = nil
	body, err := json.Marshal(c)
	if err != nil {
		return Caller{}, err
	}
	mac := hmac.New(sha256.New, root)
	mac.Write([]byte("gatework/operator/caller/v1\x00"))
	mac.Write(body)
	c.Key = mac.Sum(nil)
	return c, nil
}

// LoadIdentityKey accepts a private, absolute path to a 32-byte random key
// or its hexadecimal encoding. Do not trim arbitrary binary key bytes.
func LoadIdentityKey(path string) ([]byte, error) {
	invalid := errors.New("operator: expected a private 32-byte identity key")
	if !filepath.IsAbs(path) {
		return nil, invalid
	}
	old, err := os.Lstat(path)
	if err != nil || !privateIdentityKey(old) {
		return nil, invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, invalid
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(old, info) || !privateIdentityKey(info) {
		return nil, invalid
	}
	input, err := io.ReadAll(io.LimitReader(f, 67))
	if err != nil || len(input) > 66 {
		return nil, invalid
	}
	if len(input) == sha256.Size {
		return input, nil
	}
	input = bytes.TrimSuffix(bytes.TrimSuffix(input, []byte("\n")), []byte("\r"))
	if len(input) != 2*sha256.Size {
		return nil, invalid
	}
	key, err := hex.DecodeString(string(input))
	if err != nil {
		return nil, invalid
	}
	return key, nil
}

// IdentityFields lists the independently releasable observation fields.
func IdentityFields() []string {
	return []string{"ip", "mac", "hostname", "interface_description"}
}

// IsIdentityField recognizes only explicit field grants.
func IsIdentityField(name string) bool { return slices.Contains(IdentityFields(), name) }
