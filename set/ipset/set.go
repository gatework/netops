package ipset

import (
	"errors"
	"iter"
	"net/netip"
	"slices"
	"sort"

	"github.com/gatework/netops/v2/set"
	"github.com/gatework/netops/v2/set/internal/interval"
)

// ErrInvalidAddress reports an invalid address, prefix, range or list item.
var ErrInvalidAddress = errors.New("ipset: invalid address, prefix or range")

// Set is an immutable set of addresses. Its zero value is empty.
type Set struct {
	ranges []interval.Span[netip.Addr]
}

// New returns the union of the prefixes, masking host bits. Invalid prefixes
// fail the entire operation. New with no arguments returns the empty set.
func New(prefixes ...netip.Prefix) (Set, error) {
	rs := make([]interval.Span[netip.Addr], len(prefixes))
	for i, p := range prefixes {
		if !p.IsValid() {
			return Set{}, ErrInvalidAddress
		}
		rs[i] = prefixSpan(p)
	}
	return Set{ranges: normalize(rs)}, nil
}

// FromAddr returns a set containing one valid, unzoned address.
func FromAddr(addr netip.Addr) (Set, error) { return FromRange(addr, addr) }

// FromRange returns the closed range from through to. Endpoints must be
// unzoned, in ascending order and of the same family.
func FromRange(from, to netip.Addr) (Set, error) {
	if !validRange(from, to) {
		return Set{}, ErrInvalidAddress
	}
	return Set{ranges: []interval.Span[netip.Addr]{{Min: from, Max: to}}}, nil
}

// Contains reports whether addr belongs to s. Invalid or zoned addresses never match.
func (s Set) Contains(addr netip.Addr) bool {
	if !valid(addr) {
		return false
	}
	i := s.search(addr)
	return i < len(s.ranges) && !addr.Less(s.ranges[i].Min)
}

// ContainsPrefix reports whether s includes every address of a valid prefix.
func (s Set) ContainsPrefix(p netip.Prefix) bool {
	if !p.IsValid() {
		return false
	}
	r := prefixSpan(p)
	i := s.search(r.Min)
	return i < len(s.ranges) && !r.Min.Less(s.ranges[i].Min) && !s.ranges[i].Max.Less(r.Max)
}

// OverlapsPrefix reports whether s includes any address of a valid prefix.
func (s Set) OverlapsPrefix(p netip.Prefix) bool {
	if !p.IsValid() {
		return false
	}
	r := prefixSpan(p)
	i := s.search(r.Min)
	return i < len(s.ranges) && !r.Max.Less(s.ranges[i].Min)
}

// Equal reports whether both sets contain the same addresses.
func (s Set) Equal(other Set) bool { return slices.Equal(s.ranges, other.ranges) }

// IsSuperset reports whether s contains all addresses of other, including equality.
func (s Set) IsSuperset(other Set) bool {
	return interval.Covers(s.ranges, other.ranges, addressOrder{})
}

// IsSubset reports whether every address of s is in other, including equality.
func (s Set) IsSubset(other Set) bool { return other.IsSuperset(s) }

// IsProperSubset reports whether s is a strict subset of other.
func (s Set) IsProperSubset(other Set) bool { return !s.Equal(other) && s.IsSubset(other) }

// IsProperSuperset reports whether s strictly contains other.
func (s Set) IsProperSuperset(other Set) bool { return !s.Equal(other) && s.IsSuperset(other) }

// Overlaps reports whether the sets share at least one address.
func (s Set) Overlaps(other Set) bool {
	return interval.Overlaps(s.ranges, other.ranges, addressOrder{})
}

// Compare classifies s relative to other. Inclusion takes precedence over
// disjointness, including when either operand is empty.
func (s Set) Compare(other Set) set.Relation {
	switch {
	case s.Equal(other):
		return set.RelationEqual
	case s.IsSuperset(other):
		return set.RelationSuperset
	case s.IsSubset(other):
		return set.RelationSubset
	case s.Overlaps(other):
		return set.RelationOverlap
	default:
		return set.RelationDisjoint
	}
}

// Union returns the addresses in either set.
func (s Set) Union(other Set) Set {
	return Set{ranges: interval.Union(s.ranges, other.ranges, addressOrder{})}
}

// Intersection returns the addresses common to both sets.
func (s Set) Intersection(other Set) Set {
	return Set{ranges: interval.Intersection(s.ranges, other.ranges, addressOrder{})}
}

// Difference returns the addresses in s that are absent from other.
func (s Set) Difference(other Set) Set {
	return Set{ranges: interval.Difference(s.ranges, other.ranges, addressOrder{})}
}

// Len returns the number of canonical ranges, not the address count.
func (s Set) Len() int { return len(s.ranges) }

// IsEmpty reports whether s contains no addresses.
func (s Set) IsEmpty() bool { return s.Len() == 0 }

// Size returns the address count, or (0, false) when it exceeds uint64.
// For example, a single IPv6 /64 contains exactly 2^64 addresses.
func (s Set) Size() (uint64, bool) {
	var total uint64
	for r := range s.All() {
		width, ok := r.width()
		if !ok || width >= ^uint64(0)-total {
			return 0, false
		}
		total += width + 1
	}
	return total, true
}

// Min returns the first address, or an invalid address and false if empty.
func (s Set) Min() (netip.Addr, bool) {
	if s.IsEmpty() {
		return netip.Addr{}, false
	}
	return s.ranges[0].Min, true
}

// Max returns the last address, or an invalid address and false if empty.
func (s Set) Max() (netip.Addr, bool) {
	if s.IsEmpty() {
		return netip.Addr{}, false
	}
	return s.ranges[s.Len()-1].Max, true
}

// Ranges returns a copy of the canonical ranges in address order.
func (s Set) Ranges() []Range {
	if s.IsEmpty() {
		return nil
	}
	out := make([]Range, len(s.ranges))
	for i, r := range s.ranges {
		out[i] = Range{from: r.Min, to: r.Max}
	}
	return out
}

// All returns a reusable snapshot iterator in address order.
func (s Set) All() iter.Seq[Range] {
	return func(yield func(Range) bool) {
		for _, r := range s.ranges {
			if !yield(Range{from: r.Min, to: r.Max}) {
				return
			}
		}
	}
}

// Prefixes returns a minimal, exact CIDR cover in address order.
func (s Set) Prefixes() []netip.Prefix {
	var out []netip.Prefix
	for r := range s.All() {
		out = r.appendPrefixes(out)
	}
	return out
}

// search locates the first range ending at or after addr.
func (s Set) search(addr netip.Addr) int {
	return sort.Search(len(s.ranges), func(i int) bool { return !s.ranges[i].Max.Less(addr) })
}

func normalize(rs []interval.Span[netip.Addr]) []interval.Span[netip.Addr] {
	return interval.Normalize(rs, addressOrder{})
}
