package ipset_test

import (
	"math/bits"
	"net/netip"
	"slices"
	"testing"

	"github.com/gatework/netops/v2/set"
	"github.com/gatework/netops/v2/set/ipset"
)

// The low and high halves represent 32 individual points in different
// address families. All reference operations use bits, never intervals.
type points uint64

func point(i int) netip.Addr {
	if i < 32 {
		return netip.AddrFrom4([4]byte{192, 0, 2, byte(i)})
	}
	return netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 15: byte(i - 32)})
}

func (m points) relation(other points) set.Relation {
	switch {
	case m == other:
		return set.RelationEqual
	case m&other == other:
		return set.RelationSuperset
	case m&other == m:
		return set.RelationSubset
	case m&other != 0:
		return set.RelationOverlap
	default:
		return set.RelationDisjoint
	}
}

func checkPoints(t *testing.T, s ipset.Set, want points) {
	t.Helper()
	n, ok := s.Size()
	if !ok || int(n) != bits.OnesCount64(uint64(want)) || s.IsEmpty() != (want == 0) {
		t.Fatalf("size of %v = %d, %v, want %d", s, n, ok, bits.OnesCount64(uint64(want)))
	}
	var members points
	var prev, first, last netip.Addr
	rs := s.Ranges()
	if s.Len() != len(rs) || !slices.Equal(rs, slices.Collect(s.All())) {
		t.Fatal("iterator disagrees with ranges")
	}
	for _, r := range rs {
		if !r.From().IsValid() || r.To().Less(r.From()) || r.From().BitLen() != r.To().BitLen() {
			t.Fatalf("invalid range %v", r)
		}
		if prev.IsValid() && (!prev.Less(r.From()) || prev.Next() == r.From()) {
			t.Fatalf("non-canonical %v", rs)
		}
		prev = r.To()
	}
	ps := s.Prefixes()
	var prefixSize int
	for _, p := range ps {
		host := p.Addr().BitLen() - p.Bits()
		if host < 0 || host > 5 || p != p.Masked() {
			t.Fatalf("bad prefix %v for %v", p, s)
		}
		prefixSize += 1 << host
		var parentMembers int
		parent := netip.PrefixFrom(p.Addr(), p.Bits()-1)
		for i := range 64 {
			if p.Contains(point(i)) {
				members |= 1 << i
			}
			if parent.Contains(point(i)) && want&(1<<i) != 0 {
				parentMembers++
			}
		}
		if parentMembers == 2<<host {
			t.Fatalf("non-minimal prefix %v for %v", p, s)
		}
	}
	if members != want || prefixSize != int(n) {
		t.Fatalf("cover %v for %v differs from points %x", ps, s, want)
	}
	for i := range 64 {
		a := point(i)
		in := want&(1<<i) != 0
		if s.Contains(a) != in {
			t.Fatalf("Contains(%s) differs from model %x in %s", a, want, s)
		}
		if in {
			if !first.IsValid() {
				first = a
			}
			last = a
		}
	}
	if a, ok := s.Min(); a != first || ok != (want != 0) {
		t.Fatalf("min %s, want %s", a, first)
	}
	if a, ok := s.Max(); a != last || ok != (want != 0) {
		t.Fatalf("max %s, want %s", a, last)
	}
}

func checkAlgebra(t *testing.T, a, b ipset.Set, x, y points) {
	t.Helper()
	if a.Compare(b) != x.relation(y) || a.Overlaps(b) != (x&y != 0) || a.Equal(b) != (x == y) {
		t.Fatalf("relation of %s vs %s disagrees with %x vs %x", a, b, x, y)
	}
	if a.IsSubset(b) != (x&y == x) || a.IsSuperset(b) != (x&y == y) || a.IsProperSubset(b) != (x != y && x&y == x) || a.IsProperSuperset(b) != (x != y && x&y == y) {
		t.Fatal("subset/superset mismatch")
	}
	checkPoints(t, a.Union(b), x|y)
	checkPoints(t, a.Intersection(b), x&y)
	checkPoints(t, a.Difference(b), x&^y)
}

func TestExhaustiveMixedFamilies(t *testing.T) {
	t.Parallel()
	var sets [64]ipset.Set
	var models [64]points
	for mask := range sets {
		var b ipset.Builder
		for bit, i := range []int{0, 1, 2, 32, 33, 34} {
			if mask&(1<<bit) != 0 {
				b.AddAddr(point(i))
				models[mask] |= 1 << i
			}
		}
		var err error
		sets[mask], err = b.Build()
		if err != nil {
			t.Fatal(err)
		}
		checkPoints(t, sets[mask], models[mask])
	}
	for i, a := range sets {
		for j, b := range sets {
			checkAlgebra(t, a, b, models[i], models[j])
		}
	}
}

func FuzzSet(f *testing.F) {
	for _, seed := range [][]byte{{}, {0, 0, 31, 1, 32, 63}, {0, 0, 31, 1, 1, 30, 0, 32, 63, 1, 33, 62}, {0, 12, 25, 1, 10, 14, 1, 59, 59}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var builders [2]ipset.Builder
		var m [2]points
		for i := 0; i+2 < len(data) && i < 384; i += 3 {
			side := data[i] & 1
			a := int(data[i+1] & 63)
			b := (a & 32) | int(data[i+2]&31)
			lo, hi := min(a, b), max(a, b)
			builders[side].AddRange(point(lo), point(hi))
			for j := lo; j <= hi; j++ {
				m[side] |= 1 << j
			}
		}
		var sets [2]ipset.Set
		for i := range sets {
			var err error
			sets[i], err = builders[i].Build()
			if err != nil {
				t.Fatal(err)
			}
			checkPoints(t, sets[i], m[i])
		}
		checkAlgebra(t, sets[0], sets[1], m[0], m[1])
	})
}
