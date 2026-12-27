package set

import "github.com/gatework/netops/v2/set/internal/interval"

// Integer sweeps use the built-in ordering and arithmetic. Invoking an
// Order method through a type parameter for every endpoint dominates the
// cost of these operations on small integers.

// Union returns every member of either input in O(n+m) time.
func (s Set[T]) Union(other Set[T]) Set[T] {
	a, b := s.ranges, other.ranges
	switch {
	case len(b) == 0:
		return s
	case len(a) == 0:
		return other
	case len(a) == 1 && len(b) == 1:
		return unionPair(s, other)
	case s.IsSuperset(other):
		return s
	case other.IsSuperset(s):
		return other
	}
	out := make([]interval.Span[T], 0, max(len(a), len(b)))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i].Min <= b[j].Min {
			out = appendRange(out, a[i])
			i++
		} else {
			out = appendRange(out, b[j])
			j++
		}
	}
	for _, r := range a[i:] {
		out = appendRange(out, r)
	}
	for _, r := range b[j:] {
		out = appendRange(out, r)
	}
	return Set[T]{ranges: interval.Compact(out)}
}

// unionPair avoids a merge buffer for two single ranges.
func unionPair[T Integer](a, b Set[T]) Set[T] {
	if a.ranges[0].Min > b.ranges[0].Min {
		a, b = b, a
	}
	x, y := a.ranges[0], b.ranges[0]
	if x.Max >= y.Max {
		return a
	}
	if y.Min > x.Max && y.Min-1 > x.Max {
		return Set[T]{ranges: []interval.Span[T]{x, y}}
	}
	if x.Min == y.Min {
		return b
	}
	return Set[T]{ranges: []interval.Span[T]{{Min: x.Min, Max: y.Max}}}
}

// appendRange coalesces spans with nondecreasing starts. Subtracting one
// is safe only after proving that a smaller integer exists.
func appendRange[T Integer](out []interval.Span[T], r interval.Span[T]) []interval.Span[T] {
	if len(out) == 0 {
		return append(out, r)
	}
	last := &out[len(out)-1]
	if r.Min > last.Max && r.Min-1 > last.Max {
		return append(out, r)
	}
	last.Max = max(last.Max, r.Max)
	return out
}

// Intersection returns the common members in O(n+m) time.
func (s Set[T]) Intersection(other Set[T]) Set[T] {
	a, b := s.ranges, other.ranges
	switch {
	case separated(a, b):
		return Set[T]{}
	case other.IsSuperset(s):
		return s
	case s.IsSuperset(other):
		return other
	}
	var out []interval.Span[T]
	for len(a) > 0 && len(b) > 0 {
		x, y := a[0], b[0]
		lo, hi := max(x.Min, y.Min), min(x.Max, y.Max)
		if lo <= hi {
			if out == nil {
				out = make([]interval.Span[T], 0, min(len(a), len(b)))
			}
			out = append(out, interval.Span[T]{Min: lo, Max: hi})
		}
		if x.Max <= y.Max {
			a = a[1:]
		}
		if y.Max <= x.Max {
			b = b[1:]
		}
	}
	return Set[T]{ranges: interval.Compact(out)}
}

// Difference returns members of s absent from other in O(n+m) time.
func (s Set[T]) Difference(other Set[T]) Set[T] {
	a, b := s.ranges, other.ranges
	if !s.Overlaps(other) {
		return s
	}
	if other.IsSuperset(s) {
		return Set[T]{}
	}
	out := make([]interval.Span[T], 0, len(a))
outer:
	for _, r := range a {
		for len(b) > 0 && b[0].Max < r.Min {
			b = b[1:]
		}
		for len(b) > 0 && b[0].Min <= r.Max {
			cut := b[0]
			if r.Min < cut.Min {
				out = append(out, interval.Span[T]{Min: r.Min, Max: cut.Min - 1})
			}
			// Keep a cut reaching the right edge for the next span.
			if cut.Max >= r.Max {
				continue outer
			}
			r.Min = cut.Max + 1
			b = b[1:]
		}
		out = append(out, r)
	}
	return Set[T]{ranges: interval.Compact(out)}
}

func separated[T Integer](a, b []interval.Span[T]) bool {
	return len(a) == 0 || len(b) == 0 || a[len(a)-1].Max < b[0].Min || b[len(b)-1].Max < a[0].Min
}
