package interval

import "slices"

// Span is a non-empty closed interval. Its endpoints must be in order.
type Span[T comparable] struct {
	Min, Max T
}

// Order provides the operations needed on a discrete domain. Compare has
// the semantics of cmp.Compare. Prev must not cross address families.
type Order[T comparable] interface {
	Compare(a, b T) int
	Prev(v T) T
}

// Normalize takes ownership of spans. It sorts by start, then coalesces
// touching spans in place. No published backing array may be passed in.
func Normalize[T comparable, D Order[T]](spans []Span[T], d D) []Span[T] {
	if len(spans) < 2 {
		return spans
	}
	slices.SortFunc(spans, func(a, b Span[T]) int { return d.Compare(a.Min, b.Min) })
	out := spans[:1]
	for _, r := range spans[1:] {
		out = appendSpan(out, r, d)
	}
	return Compact(out)
}

// appendSpan requires a private destination and nondecreasing starts.
func appendSpan[T comparable, D Order[T]](out []Span[T], r Span[T], d D) []Span[T] {
	if len(out) == 0 {
		return append(out, r)
	}
	last := &out[len(out)-1]
	// A strictly smaller representable value exists, so integer Prev is safe.
	// The first IPv6 address has no predecessor, even after the last IPv4.
	if d.Compare(last.Max, r.Min) < 0 && d.Prev(r.Min) != last.Max {
		return append(out, r)
	}
	if d.Compare(last.Max, r.Max) < 0 {
		last.Max = r.Max
	}
	return out
}

// Compact releases excess storage after heavy merging.
func Compact[T comparable](spans []Span[T]) []Span[T] {
	if len(spans) == 0 {
		return nil
	}
	if cap(spans) > 16 && len(spans) < cap(spans)/4 {
		return slices.Clone(spans)
	}
	return spans
}

// Separated reports whether the outer bounds rule out any intersection.
func Separated[T comparable, D Order[T]](a, b []Span[T], d D) bool {
	return len(a) == 0 || len(b) == 0 ||
		d.Compare(a[len(a)-1].Max, b[0].Min) < 0 ||
		d.Compare(b[len(b)-1].Max, a[0].Min) < 0
}

// Covers reports whether every point in b is in a. In a canonical list
// each contiguous requested span must fit entirely inside one stored span.
func Covers[T comparable, D Order[T]](a, b []Span[T], d D) bool {
	if len(b) == 0 || same(a, b) {
		return true
	}
	if len(a) == 0 || d.Compare(a[0].Min, b[0].Min) > 0 || d.Compare(a[len(a)-1].Max, b[len(b)-1].Max) < 0 {
		return false
	}
	if len(a) == 1 {
		return true
	}
	i := 0
	for _, r := range b {
		for i < len(a) && d.Compare(a[i].Max, r.Min) < 0 {
			i++
		}
		if i == len(a) || d.Compare(a[i].Min, r.Min) > 0 || d.Compare(a[i].Max, r.Max) < 0 {
			return false
		}
	}
	return true
}

// Overlaps stops at the first intersection. The span ending before the
// opposite start cannot overlap any later span in the opposite list.
func Overlaps[T comparable, D Order[T]](a, b []Span[T], d D) bool {
	if Separated(a, b, d) {
		return false
	}
	for len(a) > 0 && len(b) > 0 {
		switch {
		case d.Compare(a[0].Max, b[0].Min) < 0:
			a = a[1:]
		case d.Compare(b[0].Max, a[0].Min) < 0:
			b = b[1:]
		default:
			return true
		}
	}
	return false
}
