package interval

// Union merges two canonical lists in one ordered pass.
func Union[T comparable, D Order[T]](a, b []Span[T], d D) []Span[T] {
	if Covers(a, b, d) {
		return a
	}
	if Covers(b, a, d) {
		return b
	}
	out := make([]Span[T], 0, len(a)+len(b))
	for len(a) != 0 && len(b) != 0 {
		if d.Compare(a[0].Min, b[0].Min) <= 0 {
			out = appendSpan(out, a[0], d)
			a = a[1:]
		} else {
			out = appendSpan(out, b[0], d)
			b = b[1:]
		}
	}
	for _, r := range a {
		out = appendSpan(out, r, d)
	}
	for _, r := range b {
		out = appendSpan(out, r, d)
	}
	return Compact(out)
}

// Intersection advances the earlier end (both on a tie). A gap in either
// input remains a gap in the output, so no coalescing is necessary.
func Intersection[T comparable, D Order[T]](a, b []Span[T], d D) []Span[T] {
	switch {
	case Separated(a, b, d):
		return nil
	case Covers(b, a, d):
		return a
	case Covers(a, b, d):
		return b
	}
	var out []Span[T]
	for len(a) > 0 && len(b) > 0 {
		x, y := a[0], b[0]
		lo, hi := x.Min, x.Max
		if d.Compare(lo, y.Min) < 0 {
			lo = y.Min
		}
		end := d.Compare(x.Max, y.Max)
		if end > 0 {
			hi = y.Max
		}
		if d.Compare(lo, hi) <= 0 {
			out = append(out, Span[T]{Min: lo, Max: hi})
		}
		if end <= 0 {
			a = a[1:]
		}
		if end >= 0 {
			b = b[1:]
		}
	}
	return out
}

type discrete[T comparable] interface {
	Order[T]
	Next(v T) T
}

// Difference removes b from a in a single sweep. A cut that reaches the
// right edge can also intersect the next span, so keep it until exhausted.
// Strict inequalities guard both predecessor and successor operations.
func Difference[T comparable, D discrete[T]](a, b []Span[T], d D) []Span[T] {
	if !Overlaps(a, b, d) {
		return a
	}
	if Covers(b, a, d) {
		return nil
	}
	var out []Span[T]
outer:
	for _, r := range a {
		for len(b) > 0 && d.Compare(b[0].Max, r.Min) < 0 {
			b = b[1:]
		}
		for len(b) > 0 && d.Compare(b[0].Min, r.Max) <= 0 {
			cut := b[0]
			if d.Compare(r.Min, cut.Min) < 0 {
				out = append(out, Span[T]{Min: r.Min, Max: d.Prev(cut.Min)})
			}
			if d.Compare(cut.Max, r.Max) >= 0 {
				continue outer
			}
			r.Min = d.Next(cut.Max)
			b = b[1:]
		}
		out = append(out, r)
	}
	return out
}

func same[T comparable](a, b []Span[T]) bool {
	return len(a) == len(b) && len(a) != 0 && &a[0] == &b[0]
}
