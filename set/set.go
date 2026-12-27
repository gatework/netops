package set

import (
	"cmp"
	"fmt"
	"iter"
	"slices"
	"strconv"
	"strings"

	"github.com/gatework/netops/v2/set/internal/interval"
)

// Integer permits every built-in integer type and types derived from them.
type Integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr
}

// Range describes the closed interval [Min, Max]. New normalizes reversed
// endpoints. The zero value is the singleton containing zero.
type Range[T Integer] struct {
	Min T
	Max T
}

// Set is an immutable set of integers. Its zero value is empty.
type Set[T Integer] struct {
	ranges []interval.Span[T]
}

var _ fmt.Stringer = Set[int]{}

// New copies and normalizes ranges, merging overlaps and adjacent intervals.
// Endpoints may be reversed. It takes O(n log n) time and O(n) space.
func New[T Integer](ranges ...Range[T]) Set[T] {
	owned := make([]interval.Span[T], len(ranges))
	for i, r := range ranges {
		owned[i] = orderedRange(r.Min, r.Max)
	}
	return Set[T]{ranges: normalize(owned)}
}

// Contains reports whether value belongs to s in O(log n) time.
func (s Set[T]) Contains(value T) bool {
	lo, hi := 0, len(s.ranges)
	for lo < hi {
		mid := lo + ((hi - lo) >> 1)
		r := s.ranges[mid]
		switch {
		case value > r.Max:
			lo = mid + 1
		case value < r.Min:
			hi = mid
		default:
			return true
		}
	}
	return false
}

// Equal reports whether both sets contain exactly the same integers.
func (s Set[T]) Equal(other Set[T]) bool {
	return slices.Equal(s.ranges, other.ranges)
}

// IsSubset reports whether every member of s is also in other, including equality.
func (s Set[T]) IsSubset(other Set[T]) bool {
	return other.IsSuperset(s)
}

// IsSuperset reports whether s includes every member of other, including equality.
func (s Set[T]) IsSuperset(other Set[T]) bool {
	a, b := s.ranges, other.ranges
	if len(b) == 0 {
		return true
	}
	if len(a) == 1 {
		return a[0].Min <= b[0].Min && a[0].Max >= b[len(b)-1].Max
	}
	if len(a) == 0 || a[0].Min > b[0].Min || a[len(a)-1].Max < b[len(b)-1].Max {
		return false
	}
	// A contiguous request cannot cross a gap in the covering set.
	i := 0
	for _, want := range b {
		for a[i].Max < want.Min {
			i++ // The bounds check above guarantees a candidate.
		}
		if a[i].Min > want.Min || a[i].Max < want.Max {
			return false
		}
	}
	return true
}

// IsProperSubset reports whether s is a strict subset of other.
func (s Set[T]) IsProperSubset(other Set[T]) bool {
	return !s.Equal(other) && s.IsSubset(other)
}

// IsProperSuperset reports whether s strictly contains other.
func (s Set[T]) IsProperSuperset(other Set[T]) bool {
	return !s.Equal(other) && s.IsSuperset(other)
}

// Overlaps reports whether s and other share at least one integer.
func (s Set[T]) Overlaps(other Set[T]) bool {
	a, b := s.ranges, other.ranges
	if separated(a, b) {
		return false
	}
	for len(a) > 0 && len(b) > 0 {
		switch {
		case a[0].Max < b[0].Min:
			a = a[1:]
		case b[0].Max < a[0].Min:
			b = b[1:]
		default:
			return true
		}
	}
	return false
}

// Compare classifies s relative to other. Inclusion takes precedence over
// disjointness, so the empty set is a strict subset of any non-empty set.
func (s Set[T]) Compare(other Set[T]) Relation {
	if s.Equal(other) {
		return RelationEqual
	}
	a, b := s.ranges, other.ranges
	if len(a) > 0 && len(b) > 0 {
		if a[len(a)-1].Max < b[0].Min || b[len(b)-1].Max < a[0].Min {
			return RelationDisjoint
		}
		// Crossing first spans prove both intersection and a gap in each
		// direction. Later spans cannot change that evidence.
		x, y := a[0], b[0]
		if x.Min < y.Min && y.Min <= x.Max && x.Max < y.Max ||
			y.Min < x.Min && x.Min <= y.Max && y.Max < x.Max {
			return RelationOverlap
		}
	}
	switch {
	case s.IsSuperset(other):
		return RelationSuperset
	case s.IsSubset(other):
		return RelationSubset
	case s.Overlaps(other):
		return RelationOverlap
	default:
		return RelationDisjoint
	}
}

// Size returns the number of integers in s, or (0, false) if it exceeds uint64.
func (s Set[T]) Size() (uint64, bool) {
	var total uint64
	for _, r := range s.ranges {
		// Modular subtraction gives the width even across signed zero.
		width := uint64(r.Max) - uint64(r.Min)
		if width >= ^uint64(0)-total {
			return 0, false
		}
		total += width + 1
	}
	return total, true
}

// Len returns the number of normalized ranges, not the number of integers.
func (s Set[T]) Len() int { return len(s.ranges) }

// IsEmpty reports whether s contains no integers.
func (s Set[T]) IsEmpty() bool { return len(s.ranges) == 0 }

// Min returns the smallest integer or (0, false) if empty.
func (s Set[T]) Min() (T, bool) {
	if s.IsEmpty() {
		return 0, false
	}
	return s.ranges[0].Min, true
}

// Max returns the largest integer or (0, false) if empty.
func (s Set[T]) Max() (T, bool) {
	if s.IsEmpty() {
		return 0, false
	}
	return s.ranges[len(s.ranges)-1].Max, true
}

// Ranges returns a copy of the canonical ranges in ascending order.
func (s Set[T]) Ranges() []Range[T] {
	if s.IsEmpty() {
		return nil
	}
	out := make([]Range[T], s.Len())
	for i, r := range s.ranges {
		out[i] = Range[T](r)
	}
	return out
}

// All returns a reusable snapshot iterator over the ranges in ascending order.
func (s Set[T]) All() iter.Seq[Range[T]] {
	return func(yield func(Range[T]) bool) {
		for _, r := range s.ranges {
			if !yield(Range[T](r)) {
				return
			}
		}
	}
}

// String formats s as ascending closed ranges, for example "{[1,4], [7,10]}".
// The empty set is "{}". Endpoints use decimal notation, including for types
// that define their own formatting methods.
func (s Set[T]) String() string {
	var b strings.Builder
	// Writes to strings.Builder cannot fail.
	_ = b.WriteByte('{')
	for i, r := range s.ranges {
		if i > 0 {
			_, _ = b.WriteString(", ")
		}
		_ = b.WriteByte('[')
		_, _ = b.WriteString(formatInteger(r.Min))
		_ = b.WriteByte(',')
		_, _ = b.WriteString(formatInteger(r.Max))
		_ = b.WriteByte(']')
	}
	_ = b.WriteByte('}')
	return b.String()
}

func formatInteger[T Integer](value T) string {
	if value < 0 {
		return strconv.FormatInt(int64(value), 10)
	}
	return strconv.FormatUint(uint64(value), 10)
}

func orderedRange[T Integer](lo, hi T) interval.Span[T] {
	return interval.Span[T]{Min: min(lo, hi), Max: max(lo, hi)}
}

func normalize[T Integer](rs []interval.Span[T]) []interval.Span[T] {
	// Already canonical input needs neither a sort nor a second copy.
	for i := 1; i < len(rs); i++ {
		if rs[i-1].Max >= rs[i].Min || rs[i-1].Max == rs[i].Min-1 {
			return interval.Normalize(rs, integerOrder[T]{})
		}
	}
	return rs
}

type integerOrder[T Integer] struct{}

func (integerOrder[T]) Compare(a, b T) int { return cmp.Compare(a, b) }
func (integerOrder[T]) Prev(v T) T         { return v - 1 }
