package set_test

import (
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"

	"github.com/gatework/netops/v2/set"
)

func TestNew(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input []set.Range[int]
		want  []set.Range[int]
	}{
		{name: "empty"},
		{
			name:  "zero singleton",
			input: []set.Range[int]{{}},
			want:  []set.Range[int]{{Min: 0, Max: 0}},
		},
		{
			name:  "reversed endpoints",
			input: []set.Range[int]{{Min: 4, Max: 1}},
			want:  []set.Range[int]{{Min: 1, Max: 4}},
		},
		{
			name:  "unordered disjoint ranges",
			input: []set.Range[int]{{Min: 7, Max: 10}, {Min: 4, Max: 1}},
			want:  []set.Range[int]{{Min: 1, Max: 4}, {Min: 7, Max: 10}},
		},
		{
			name:  "overlapping ranges",
			input: []set.Range[int]{{Min: 1, Max: 4}, {Min: 3, Max: 10}},
			want:  []set.Range[int]{{Min: 1, Max: 10}},
		},
		{
			name:  "touching endpoints",
			input: []set.Range[int]{{Min: 4, Max: 9}, {Min: 1, Max: 4}},
			want:  []set.Range[int]{{Min: 1, Max: 9}},
		},
		{
			name:  "adjacent ranges",
			input: []set.Range[int]{{Min: 3, Max: 4}, {Min: 1, Max: 2}},
			want:  []set.Range[int]{{Min: 1, Max: 4}},
		},
		{
			name: "nested and repeated ranges",
			input: []set.Range[int]{
				{Min: 3, Max: 7}, {Min: 1, Max: 10}, {Min: 1, Max: 4}, {Min: 1, Max: 10},
			},
			want: []set.Range[int]{{Min: 1, Max: 10}},
		},
		{
			name:  "negative through zero",
			input: []set.Range[int]{{Min: -1, Max: -4}, {Min: 0, Max: 0}, {Min: 1, Max: 2}},
			want:  []set.Range[int]{{Min: -4, Max: 2}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			requireRanges(t, set.New(tt.input...), tt.want)
		})
	}
}

func TestBuilder_Add(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		lo   int
		hi   int
		want []set.Range[int]
	}{
		{
			name: "before", lo: -4, hi: -2,
			want: []set.Range[int]{{Min: -4, Max: -2}, {Min: 1, Max: 4}, {Min: 7, Max: 10}},
		},
		{
			name: "after", lo: 15, hi: 12,
			want: []set.Range[int]{{Min: 1, Max: 4}, {Min: 7, Max: 10}, {Min: 12, Max: 15}},
		},
		{
			name: "contained", lo: 3, hi: 2,
			want: []set.Range[int]{{Min: 1, Max: 4}, {Min: 7, Max: 10}},
		},
		{
			name: "bridge", lo: 5, hi: 6,
			want: []set.Range[int]{{Min: 1, Max: 10}},
		},
		{
			name: "overlap both", lo: 3, hi: 9,
			want: []set.Range[int]{{Min: 1, Max: 10}},
		},
		{
			name: "cover all", lo: -1, hi: 20,
			want: []set.Range[int]{{Min: -1, Max: 20}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := set.New(set.Range[int]{Min: 1, Max: 4}, set.Range[int]{Min: 7, Max: 10})
			var b set.Builder[int]
			b.AddSet(s)
			b.Add(tt.lo, tt.hi)
			requireRanges(t, b.Build(), tt.want)
		})
	}

	var zero set.Builder[int]
	requireRanges(t, zero.Build(), nil)
	zero.Add(0, 0)
	requireRanges(t, zero.Build(), []set.Range[int]{{Min: 0, Max: 0}})
}

func TestSetAlgebra(t *testing.T) {
	t.Parallel()
	// These ranges come from the Perl interSet regression case.
	leftRanges := []set.Range[int]{{Min: 1, Max: 2}, {Min: 4, Max: 10}, {Min: 12, Max: 15}}
	rightRanges := []set.Range[int]{{Min: 3, Max: 7}, {Min: 9, Max: 16}}
	left, right := set.New(leftRanges...), set.New(rightRanges...)
	wantUnion := []set.Range[int]{{Min: 1, Max: 16}}
	wantIntersection := []set.Range[int]{{Min: 4, Max: 7}, {Min: 9, Max: 10}, {Min: 12, Max: 15}}
	requireRanges(t, left.Union(right), wantUnion)
	requireRanges(t, left.Intersection(right), wantIntersection)
	var b set.Builder[int]
	b.AddSet(left)
	b.AddSet(right)
	requireRanges(t, b.Build(), wantUnion)
	requireRanges(t, left, leftRanges)
	requireRanges(t, right, rightRanges)
	requireRanges(t, left.Union(left), leftRanges)

	var empty set.Set[int]
	requireRanges(t, left.Union(empty), leftRanges)
	requireRanges(t, empty.Union(left), leftRanges)
	requireRanges(t, left.Intersection(empty), nil)
	requireRanges(t, empty.Intersection(left), nil)
	requireRanges(t, empty, nil)
}

func TestContains(t *testing.T) {
	t.Parallel()
	s := set.New(set.Range[int]{Min: -4, Max: -2}, set.Range[int]{Min: 0, Max: 3})
	for point := -6; point <= 5; point++ {
		want := (point >= -4 && point <= -2) || (point >= 0 && point <= 3)
		if got := s.Contains(point); got != want {
			t.Fatalf("Contains(%d) = %v, want %v", point, got, want)
		}
	}
}

func TestSetRelations(t *testing.T) {
	t.Parallel()
	base := set.New(set.Range[int]{Min: 1, Max: 4}, set.Range[int]{Min: 7, Max: 10})
	tests := []struct {
		name  string
		other []set.Range[int]
		want  set.Relation
	}{
		{
			name:  "equal despite segmentation",
			other: []set.Range[int]{{Min: 7, Max: 10}, {Min: 1, Max: 2}, {Min: 3, Max: 4}},
			want:  set.RelationEqual,
		},
		{
			name:  "strict superset",
			other: []set.Range[int]{{Min: 1, Max: 4}, {Min: 8, Max: 9}},
			want:  set.RelationSuperset,
		},
		{
			name:  "strict subset",
			other: []set.Range[int]{{Min: 1, Max: 4}, {Min: 7, Max: 11}},
			want:  set.RelationSubset,
		},
		{
			name:  "partial overlap",
			other: []set.Range[int]{{Min: 1, Max: 5}, {Min: 8, Max: 9}},
			want:  set.RelationOverlap,
		},
		{
			name:  "disjoint",
			other: []set.Range[int]{{Min: 5, Max: 6}},
			want:  set.RelationDisjoint,
		},
		{name: "contains empty", want: set.RelationSuperset},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			requireRelation(t, base, set.New(tt.other...), tt.want)
		})
	}
	requireRelation(t, set.New[int](), set.New[int](), set.RelationEqual)
	requireRelation(t, set.New[int](), base, set.RelationSubset)
}

func TestSetIsolation(t *testing.T) {
	t.Parallel()
	input := make([]set.Range[int], 3, 8)
	copy(input, []set.Range[int]{{Min: 8, Max: 7}, {Min: 1, Max: 2}, {Min: 3, Max: 4}})
	savedInput := slices.Clone(input)
	original := set.New(input...)
	if !slices.Equal(input, savedInput) {
		t.Fatal("New modified its caller's input slice")
	}
	input[0] = set.Range[int]{Min: -100, Max: 100}
	returned := original.Ranges()
	returned[0] = set.Range[int]{Min: -100, Max: 100}
	want := []set.Range[int]{{Min: 1, Max: 4}, {Min: 7, Max: 8}}
	requireRanges(t, original, want)

	var b set.Builder[int]
	b.AddSet(original)
	empty := set.New[int]()
	copies := []set.Set[int]{
		original, b.Build(), original.Union(empty), empty.Union(original),
		original.Intersection(original), original.Difference(empty),
	}
	b.Add(5, 6)
	b.Add(9, 10)
	requireRanges(t, b.Build(), []set.Range[int]{{Min: 1, Max: 10}})
	b.Reset()
	b.Add(0, 0)
	requireRanges(t, b.Build(), []set.Range[int]{{}})
	if err := original.UnmarshalText([]byte("1-10")); err != nil {
		t.Fatal(err)
	}
	for _, independent := range copies {
		requireRanges(t, independent, want)
		if err := independent.UnmarshalText([]byte("-10-0,100-200")); err != nil {
			t.Fatal(err)
		}
		requireRanges(t, original, []set.Range[int]{{Min: 1, Max: 10}})
	}
	for _, result := range []set.Set[int]{
		original.Intersection(empty), empty.Intersection(original), empty.Union(empty), original.Difference(original),
	} {
		requireRanges(t, result, nil)
		if err := result.UnmarshalText([]byte("99")); err != nil {
			t.Fatal(err)
		}
		requireRanges(t, empty, nil)
		requireRanges(t, original, []set.Range[int]{{Min: 1, Max: 10}})
	}
}

func TestAll(t *testing.T) {
	t.Parallel()
	want := []set.Range[int]{{Min: 1, Max: 2}, {Min: 7, Max: 8}}
	s := set.New(want...)
	snapshot := s.All()
	if err := s.UnmarshalText([]byte("1-10")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := slices.Collect(snapshot); !slices.Equal(got, want) {
			t.Fatalf("snapshot = %v, want %v", got, want)
		}
	}
	var calls int
	snapshot(func(r set.Range[int]) bool {
		calls++
		r.Min = -100 // The yielded value belongs to the caller.
		s = s.Union(set.New(r))
		return false
	})
	if calls != 1 {
		t.Fatalf("early exit yielded %d ranges", calls)
	}
	if got := slices.Collect(snapshot); !slices.Equal(got, want) {
		t.Fatalf("mutation during iteration changed snapshot: %v", got)
	}
	var empty set.Set[int]
	emptySnapshot := empty.All()
	if err := empty.UnmarshalText([]byte("0")); err != nil {
		t.Fatal(err)
	}
	if got := slices.Collect(emptySnapshot); len(got) != 0 {
		t.Fatalf("empty snapshot changed: %v", got)
	}
}

type port uint16
type signedInteger int64

func (signedInteger) String() string { return "custom" }
func (signedInteger) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte("custom"))
}

func TestString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		set  fmt.Stringer
		want string
	}{
		{name: "empty", set: set.New[int](), want: "{}"},
		{
			name: "ranges",
			set:  set.New(set.Range[int]{Min: 7, Max: 10}, set.Range[int]{Min: -4, Max: 1}),
			want: "{[-4,1], [7,10]}",
		},
		{
			name: "full signed domain",
			set:  set.New(set.Range[int64]{Min: math.MinInt64, Max: math.MaxInt64}),
			want: "{[-9223372036854775808,9223372036854775807]}",
		},
		{
			name: "full unsigned domain",
			set:  set.New(set.Range[uint64]{Min: 0, Max: math.MaxUint64}),
			want: "{[0,18446744073709551615]}",
		},
		{
			name: "custom formatting does not affect endpoints",
			set:  set.New(set.Range[signedInteger]{Min: -2, Max: 3}),
			want: "{[-2,3]}",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.set.String(); got != tt.want {
				t.Fatalf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIntegerTypes(t *testing.T) {
	t.Parallel()
	t.Run("int", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[int](t, math.MinInt, math.MaxInt)
	})
	t.Run("int8", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[int8](t, math.MinInt8, math.MaxInt8)
	})
	t.Run("int16", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[int16](t, math.MinInt16, math.MaxInt16)
	})
	t.Run("int32", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[int32](t, math.MinInt32, math.MaxInt32)
	})
	t.Run("int64", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[int64](t, math.MinInt64, math.MaxInt64)
	})
	t.Run("uint", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[uint](t, 0, math.MaxUint)
	})
	t.Run("uint8", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[uint8](t, 0, math.MaxUint8)
	})
	t.Run("uint16", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[uint16](t, 0, math.MaxUint16)
	})
	t.Run("uint32", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[uint32](t, 0, math.MaxUint32)
	})
	t.Run("uint64", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[uint64](t, 0, math.MaxUint64)
	})
	t.Run("uintptr", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[uintptr](t, 0, ^uintptr(0))
	})
	t.Run("named unsigned", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[port](t, 0, math.MaxUint16)
	})
	t.Run("named signed", func(t *testing.T) {
		t.Parallel()
		testIntegerBounds[signedInteger](t, math.MinInt64, math.MaxInt64)
	})
}

func testIntegerBounds[T set.Integer](t *testing.T, lo, hi T) {
	t.Helper()
	fullRange := []set.Range[T]{{Min: lo, Max: hi}}
	full := set.New(set.Range[T]{Min: hi, Max: lo})
	requireRanges(t, full, fullRange)
	if !full.Contains(lo) || !full.Contains(hi) {
		t.Fatal("full domain does not contain its endpoints")
	}
	endpoints := []set.Range[T]{{Min: lo, Max: lo}, {Min: hi, Max: hi}}
	edges := set.New(endpoints...)
	requireRanges(t, edges, endpoints)
	if edges.Contains(lo+1) || edges.Contains(hi-1) {
		t.Fatal("separated endpoints cover a gap")
	}
	requireRanges(t, edges.Intersection(full), endpoints)
	requireRanges(t, full.Union(edges), fullRange)
	requireRelation(t, edges, full, set.RelationSubset)
	requireRanges(t, full.Difference(edges), []set.Range[T]{{Min: lo + 1, Max: hi - 1}})
	requireRanges(t, full.Difference(set.New(set.Range[T]{Min: lo + 1, Max: hi - 1})), endpoints)
	requireTextRoundTrip(t, full)
	if n, ok := full.Size(); ok != (uint64(hi)-uint64(lo) != math.MaxUint64) || n != uint64(hi)-uint64(lo)+1 {
		t.Fatalf("Size on %v = (%d,%t)", full, n, ok)
	}
	var b set.Builder[T]
	b.AddSet(edges)
	b.Add(lo+1, lo+1)
	b.Add(hi-1, hi-1)
	edges = b.Build()
	requireRanges(t, edges, []set.Range[T]{{Min: lo, Max: lo + 1}, {Min: hi - 1, Max: hi}})
	b.Add(hi-2, lo+2)
	edges = b.Build()
	requireRanges(t, edges, fullRange)
	edges = edges.Union(edges)
	requireRanges(t, edges, fullRange)
	requireRanges(t, set.New(endpoints[0]).Intersection(set.New(endpoints[1])), nil)
}

func TestRelation(t *testing.T) {
	t.Parallel()
	for i, want := range []string{"unknown", "equal", "superset", "subset", "invalid", "overlap", "disjoint", "invalid"} {
		r := set.Relation(i)
		if r.String() != want || r.Valid() != (want != "unknown" && want != "invalid") {
			t.Fatalf("relation %d = %v, valid %v", i, r, r.Valid())
		}
	}
}

func TestSet_ConcurrentSnapshots(t *testing.T) {
	t.Parallel()
	var b set.Builder[int]
	b.Add(3, 8)
	first := b.Build()
	snapshot := first.All()
	want := first.Ranges()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				if !first.Contains(6) || !slices.Equal(slices.Collect(snapshot), want) {
					t.Error("snapshot changed")
					return
				}
			}
		})
	}
	for i := range 100 {
		b.Reset()
		b.Add(i, i+3)
		s := b.Build()
		if !s.Contains(i) {
			t.Errorf("missing %d", i)
		}
	}
	wg.Wait()
}

func TestSet_PredicateAllocations(t *testing.T) {
	a := set.New(set.Range[int]{Min: 1, Max: 6})
	b := set.New(set.Range[int]{Min: 5, Max: 10})
	if allocs := testing.AllocsPerRun(100, func() {
		if !a.Contains(3) || !a.Overlaps(b) || a.IsSuperset(b) || a.Compare(b) != set.RelationOverlap {
			t.Fatal("bad predicates")
		}
	}); allocs != 0 {
		t.Fatalf("allocations per query = %g", allocs)
	}
}

func TestBuilder_PublishedStorage(t *testing.T) {
	t.Parallel()
	// A merged input can have spare capacity. Sorting after another
	// addition must not overwrite either the source or an earlier result.
	src := set.New(set.Range[int]{Min: 3, Max: 5}, set.Range[int]{Min: 5, Max: 6}, set.Range[int]{Min: 10, Max: 10})
	var b set.Builder[int]
	b.AddSet(src)
	b.AddSet(set.Set[int]{})
	before := b.Build()
	b.Add(0, 0)
	after := b.Build()
	b.Add(1, 9)
	final := b.Build()
	if src.Compact() != "3-6,10" || !src.Equal(before) || after.Compact() != "0,3-6,10" || final.Compact() != "0-10" || !final.Equal(b.Build()) {
		t.Fatalf("published spans changed: %v %v %v %v", src, before, after, final)
	}
}

func TestSet_Reuse(t *testing.T) {
	a := set.New(set.Range[int]{Min: 1, Max: 3}, set.Range[int]{Min: 9, Max: 11})
	sub := set.New(set.Range[int]{Min: 2, Max: 2}, set.Range[int]{Min: 10, Max: 11})
	gap := set.New(set.Range[int]{Min: 4, Max: 8})
	if n := testing.AllocsPerRun(100, func() {
		if !a.Union(sub).Equal(a) || !a.Intersection(sub).Equal(sub) || !a.Difference(sub.Union(a)).IsEmpty() || !a.Difference(gap).Equal(a) {
			t.Fatal("incorrect reuse")
		}
	}); n != 0 {
		t.Fatalf("allocations per identity = %g", n)
	}
}
