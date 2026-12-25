package interval

import "slices"

// Buffer owns unpublished additions or holds a clipped, immutable snapshot.
// It must not be copied after use. Its zero value is empty.
type Buffer[T comparable] struct {
	spans []Span[T]
	dirty bool
}

// Add appends an ordered span. Appending to a snapshot always detaches.
func (b *Buffer[T]) Add(r Span[T]) {
	if len(b.spans) == 0 {
		// A singleton is already canonical and has no spare capacity.
		b.spans = []Span[T]{r}
		return
	}
	b.spans = append(b.spans, r)
	b.dirty = true
}

// AddSet incorporates a canonical, immutable list. A first list can be shared.
func (b *Buffer[T]) AddSet(rs []Span[T]) {
	if len(rs) == 0 {
		return
	}
	if len(b.spans) == 0 {
		b.spans = slices.Clip(rs)
		return
	}
	b.spans = append(b.spans, rs...)
	b.dirty = true
}

// Build normalizes private spans once, then publishes the result. Clipping
// forces the next non-empty append to allocate before a future in-place sort.
func (b *Buffer[T]) Build(normalize func([]Span[T]) []Span[T]) []Span[T] {
	if b.dirty {
		b.spans = slices.Clip(normalize(b.spans))
		b.dirty = false
	}
	return b.spans
}
