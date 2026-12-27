package set

import "github.com/gatework/netops/v2/set/internal/interval"

// Builder collects integer ranges for a single sort and merge at Build.
// The zero value is ready for use. Do not copy a Builder after first use.
type Builder[T Integer] struct {
	buf interval.Buffer[T]
}

// Add includes the closed interval between lo and hi, in either order.
func (b *Builder[T]) Add(lo, hi T) {
	b.buf.Add(orderedRange(lo, hi))
}

// AddSet includes all members of s.
func (b *Builder[T]) AddSet(s Set[T]) {
	b.buf.AddSet(s.ranges)
}

// Build returns an immutable snapshot in O(n log n) time. Further additions
// and resets cannot change earlier results.
func (b *Builder[T]) Build() Set[T] {
	return Set[T]{ranges: b.buf.Build(normalize[T])}
}

// Reset discards all accumulated ranges.
func (b *Builder[T]) Reset() {
	*b = Builder[T]{}
}
