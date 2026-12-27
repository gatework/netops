package ipset_test

import (
	"errors"
	"math"
	"net/netip"
	"slices"
	"sync"
	"testing"

	"github.com/gatework/netops/v2/set"
	"github.com/gatework/netops/v2/set/ipset"
)

func mustParse(tb testing.TB, text string) ipset.Set {
	tb.Helper()
	s, err := ipset.Parse(text)
	if err != nil {
		tb.Fatalf("Parse(%q): %v", text, err)
	}
	return s
}

func TestPolicyCoverage(t *testing.T) {
	t.Parallel()
	have := mustParse(t, "192.0.2.0/25")
	want := mustParse(t, "192.0.2.64-192.0.2.191")
	if have.Compare(want) != set.RelationOverlap || !have.Overlaps(want) || have.IsSuperset(want) {
		t.Fatal("partial coverage misclassified")
	}
	if got := have.Intersection(want).String(); got != "192.0.2.64/26" {
		t.Fatalf("covered = %s", got)
	}
	if got := want.Difference(have).String(); got != "192.0.2.128/26" {
		t.Fatalf("missing = %s", got)
	}
	gap := mustParse(t, "192.0.2.0/26,192.0.2.128/25,2001:db8::/64")
	for _, tc := range []struct {
		prefix    string
		full, any bool
	}{
		{"192.0.2.0/24", false, true}, {"192.0.2.64/26", false, false},
		{"192.0.2.0/26", true, true}, {"192.0.2.255/31", true, true},
		{"192.0.2.255/32", true, true}, {"0.0.0.0/0", false, true},
		{"2001:db8::ff/127", true, true}, {"2001:db8::/128", true, true},
		{"2001:db8::/63", false, true}, {"2001:db8:0:1::/64", false, false},
		{"::/0", false, true}, {"::ffff:192.0.2.0/120", false, false},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			t.Parallel()
			p := netip.MustParsePrefix(tc.prefix)
			if gap.ContainsPrefix(p) != tc.full || gap.OverlapsPrefix(p) != tc.any {
				t.Fatalf("wrong match for %s in %v", p, gap)
			}
		})
	}
}

func TestSet_Families(t *testing.T) {
	t.Parallel()
	v4 := mustParse(t, "0.0.0.0/0")
	v6 := mustParse(t, "::/0")
	both := v4.Union(v6)
	mapped := netip.MustParseAddr("::ffff:192.0.2.1")
	if v4.Contains(mapped) || !v6.Contains(mapped) || !v4.Contains(mapped.Unmap()) || v6.Contains(mapped.Unmap()) {
		t.Fatal("implicit unmapping")
	}
	if both.String() != "0.0.0.0/0,::/0" || both.Len() != 2 || v4.Overlaps(v6) || !both.Difference(v6).Equal(v4) || !both.Intersection(v6).Equal(v6) {
		t.Fatal("families not separated")
	}
	if both.Contains(netip.Addr{}) || both.Contains(netip.MustParseAddr("fe80::1%en0")) || both.ContainsPrefix(netip.Prefix{}) || both.OverlapsPrefix(netip.Prefix{}) {
		t.Fatal("invalid lookup matched")
	}
	for _, text := range []string{"0.0.0.0", "255.255.255.255", "::", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "::ffff:192.0.2.1"} {
		addr := netip.MustParseAddr(text)
		member, err := ipset.FromAddr(addr)
		if err != nil || !both.Contains(addr) || !both.Difference(member).Union(member).Equal(both) || both.Difference(member).Contains(addr) {
			t.Errorf("boundary %s: %v", text, err)
		}
	}
}

func TestSet_Size(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text string
		size uint64
		ok   bool
	}{
		{"0.0.0.0/0", 1 << 32, true},
		{"2001:db8::/65", 1 << 63, true},
		{"::1-::ffff:ffff:ffff:ffff", math.MaxUint64, true},
		{"::/64", 0, false},
		{"::/0", 0, false},
		{"::/65,2001:db8::/65", 0, false},
		{"0.0.0.0,::1-::ffff:ffff:ffff:ffff", 0, false},
		{"::ffff:ffff:ffff:fffe-0:0:0:1::1", 4, true},
		{"::1-0:0:0:1::1", 0, false},
		{"255.255.255.255,::", 2, true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			s := mustParse(t, tc.text)
			if n, ok := s.Size(); n != tc.size || ok != tc.ok {
				t.Fatalf("got (%d,%v)", n, ok)
			}
			back, err := ipset.New(s.Prefixes()...)
			if err != nil || !s.Equal(back) {
				t.Fatalf("prefix cover %v: %v", back, err)
			}
		})
	}
}

func TestBuilder(t *testing.T) {
	t.Parallel()
	var b ipset.Builder
	first, err := b.Build()
	if err != nil || !first.IsEmpty() {
		t.Fatal("zero builder")
	}
	b.AddAddr(netip.MustParseAddr("192.0.2.9"))
	b.AddPrefix(netip.MustParsePrefix("192.0.2.5/30"))
	b.AddRange(netip.MustParseAddr("192.0.2.8"), netip.MustParseAddr("192.0.2.10"))
	s, err := b.Build()
	if err != nil || s.String() != "192.0.2.4-192.0.2.10" {
		t.Fatalf("build: %s %v", s, err)
	}
	snapshot := s.All()
	want := s.Ranges()
	copyOfS := s
	b.AddSet(mustParse(t, "::/0"))
	both, err := b.Build()
	if err != nil || both.Len() != 2 {
		t.Fatalf("second build: %s %v", both, err)
	}
	b.Reset()
	b.AddSet(first)
	rs := s.Ranges()
	rs[0] = ipset.Range{}
	if !slices.Equal(want, s.Ranges()) {
		t.Fatal("Ranges leaked stored state")
	}
	calls := 0
	both.All()(func(ipset.Range) bool { calls++; return false })
	if calls != 1 {
		t.Fatal("iterator ignored early stop")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				if !slices.Equal(slices.Collect(snapshot), want) || !both.IsSuperset(copyOfS) {
					t.Error("shared snapshot changed")
					return
				}
			}
		})
	}
	for range 100 {
		if err := s.UnmarshalText([]byte("::1")); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	if !slices.Equal(copyOfS.Ranges(), want) || !slices.Equal(slices.Collect(snapshot), want) {
		t.Fatal("snapshot changed")
	}
}

func TestBuilder_RejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	v4 := netip.MustParseAddr("192.0.2.1")
	v6 := netip.MustParseAddr("2001:db8::")
	zoned := v6.WithZone("eth0")
	if _, err := ipset.New(netip.MustParsePrefix("192.0.2.0/24"), netip.Prefix{}); !errors.Is(err, ipset.ErrInvalidAddress) {
		t.Fatal(err)
	}
	for _, pair := range [][2]netip.Addr{{{}, v4}, {v6, {}}, {v4, v4.Prev()}, {v6, v4}, {v4, v6}, {zoned, zoned}} {
		if s, err := ipset.FromRange(pair[0], pair[1]); !errors.Is(err, ipset.ErrInvalidAddress) || !s.IsEmpty() {
			t.Fatalf("accepted %v", pair)
		}
	}
	for _, bad := range []func(*ipset.Builder){
		func(b *ipset.Builder) { b.AddAddr(netip.Addr{}) },
		func(b *ipset.Builder) { b.AddRange(v4, v6) },
		func(b *ipset.Builder) { b.AddPrefix(netip.Prefix{}) },
	} {
		var b ipset.Builder
		b.AddAddr(v4)
		bad(&b)
		b.AddPrefix(netip.MustParsePrefix("::/0"))
		b.AddAddr(v6)
		b.AddSet(mustParse(t, "192.0.2.2"))
		for range 2 {
			if s, err := b.Build(); !s.IsEmpty() || !errors.Is(err, ipset.ErrInvalidAddress) {
				t.Fatalf("partial result: %v, %v", s, err)
			}
		}
		b.Reset()
		b.AddAddr(v6)
		if s, err := b.Build(); err != nil || !s.Contains(v6) {
			t.Fatalf("reset did not clear error: %v, %v", s, err)
		}
	}
}

func TestSet_PredicateAllocations(t *testing.T) {
	a := mustParse(t, "192.0.2.0/25,2001:db8::/64")
	b := mustParse(t, "192.0.2.64-192.0.2.191")
	p := netip.MustParsePrefix("2001:db8::1/112")
	if n := testing.AllocsPerRun(100, func() {
		if !a.Contains(p.Addr()) || !a.ContainsPrefix(p) || !a.OverlapsPrefix(p) || a.IsSubset(b) || !a.Overlaps(b) || a.Compare(b) != set.RelationOverlap {
			t.Fatal("bad predicates")
		}
	}); n != 0 {
		t.Fatalf("allocations per query = %g", n)
	}
}

func TestBuilder_PublishedStorage(t *testing.T) {
	t.Parallel()
	src := mustParse(t, "192.0.2.7,192.0.2.8,192.0.2.8")
	var b ipset.Builder
	b.AddSet(src)
	before, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	b.AddAddr(netip.MustParseAddr("192.0.2.1"))
	after, err := b.Build()
	if err != nil || src.String() != "192.0.2.7-192.0.2.8" || !before.Equal(src) || after.Len() != 2 {
		t.Fatalf("published spans changed: %v %v %v %v", src, before, after, err)
	}
}

func TestSet_Reuse(t *testing.T) {
	a := mustParse(t, "192.0.2.0/28,2001:db8::/32")
	sub := mustParse(t, "192.0.2.4,2001:db8::1")
	gap := mustParse(t, "198.51.100.1")
	if n := testing.AllocsPerRun(100, func() {
		if !a.Union(sub).Equal(a) || !a.Intersection(sub).Equal(sub) || !a.Difference(sub.Union(a)).IsEmpty() || !a.Difference(gap).Equal(a) {
			t.Fatal("incorrect reuse")
		}
	}); n != 0 {
		t.Fatalf("allocations per identity = %g", n)
	}
}

func TestSet_MappedResidual(t *testing.T) {
	t.Parallel()
	wide := mustParse(t, "::fffe:0:0/95")
	remaining := wide.Difference(mustParse(t, "::fffe:0:0/96"))
	if remaining.String() != "::ffff:0.0.0.0/96" || remaining.Overlaps(mustParse(t, "0.0.0.0/0")) {
		t.Fatalf("difference changed address family: %s", remaining)
	}
	text, err := remaining.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	var back ipset.Set
	if err := back.UnmarshalText(text); err != nil || !back.Equal(remaining) {
		t.Fatalf("mapped residual did not round trip: %s %v", back, err)
	}
}
