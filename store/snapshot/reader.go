package snapshot

import (
	"context"
	"slices"
	"sync"

	"github.com/gatework/netops/v2/device"
)

// SetReader retains at most one verified manifest for repeated queries. Its
// zero value is ready for concurrent use. Do not copy it after first use.
type SetReader struct {
	mu   sync.Mutex
	last *Set
}

// OpenBoundSetAt reads and verifies the manifest on every call. Only the
// decode and private address index are reusable. Binding is always performed
// against the caller's current inventory. No configuration body is cached.
func (r *SetReader) OpenBoundSetAt(ctx context.Context, snapshotsDir, environment, id string, members *device.Inventory) (*Set, error) {
	root, body, err := readManifest(ctx, snapshotsDir, id)
	if err != nil {
		return nil, err
	}
	// Very large imports are valid, but do not pin them in a long-lived reader.
	const maxCachedManifest = 4 << 20
	var s *Set
	reuse := len(body) <= maxCachedManifest
	if reuse {
		s, err = r.cached(ctx, root, id, body)
	} else {
		s, err = decodeSet(root, id, body)
	}
	if err != nil {
		return nil, err
	}
	if err := s.bind(ctx, environment, members); err != nil {
		return nil, err
	}
	if !reuse {
		return s, nil
	}
	// Callers own all exported fields. The private read-only index never
	// returns a device without cloning its labels.
	out := *s
	out.Manifest.Skipped = slices.Clone(s.Manifest.Skipped)
	out.Manifest.Members = slices.Clone(s.Manifest.Members)
	for i := range out.Manifest.Members {
		m := &out.Manifest.Members[i]
		m.Device = m.Device.Clone()
	}
	return &out, ctx.Err()
}

func (r *SetReader) cached(ctx context.Context, root, id string, body []byte) (*Set, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.last != nil && r.last.ID == id && r.last.root == root {
		return r.last, nil
	}
	s, err := decodeSet(root, id, body)
	if err != nil {
		return nil, err
	}
	r.last = s
	return s, nil
}
