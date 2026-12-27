package set_test

import (
	"slices"
	"testing"

	"github.com/gatework/netops/v2/set"
)

func TestExhaustiveSmallDomain(t *testing.T) {
	t.Parallel()
	const count = 1 << 6
	sets := make([]set.Set[int], count)
	models := make([]pointModel, count)
	for mask := range count {
		var b set.Builder[int]
		for bit := 5; bit >= 0; bit-- {
			if mask&(1<<bit) != 0 {
				point := bit - 2
				b.Add(point, point)
				models[mask][point+128] = true
			}
		}
		s := b.Build()
		sets[mask] = s
		requireTextRoundTrip(t, s)
		requireModel(t, s, models[mask])
		s = s.Union(s)
		requireModel(t, s, models[mask])
	}
	for left := range count {
		for right := range count {
			a, b := sets[left], sets[right]
			requireModel(t, a.Union(b), models[left|right])
			requireModel(t, a.Intersection(b), models[left&right])
			requireModel(t, a.Difference(b), models[left&^right])
			var merged set.Builder[int]
			merged.AddSet(a)
			merged.AddSet(b)
			requireModel(t, merged.Build(), models[left|right])
			requireRelation(t, a, b, modelRelation(models[left], models[right]))
		}
	}
	for i, s := range sets {
		requireModel(t, s, models[i])
	}
}

// pointModel is an independent oracle for the finite domain [-128, 127].
// It performs pointwise operations without using any interval algorithm.
type pointModel [256]bool

func (m *pointModel) add(lo, hi int8) {
	first, last := int(lo)+128, int(hi)+128
	if first > last {
		first, last = last, first
	}
	for i := first; i <= last; i++ {
		m[i] = true
	}
}

func modelRelation(left, right pointModel) set.Relation {
	var leftOnly, rightOnly, common bool
	for i := range left {
		common = common || (left[i] && right[i])
		leftOnly = leftOnly || (left[i] && !right[i])
		rightOnly = rightOnly || (right[i] && !left[i])
	}
	switch {
	case leftOnly && rightOnly && common:
		return set.RelationOverlap
	case leftOnly && rightOnly:
		return set.RelationDisjoint
	case leftOnly:
		return set.RelationSuperset
	case rightOnly:
		return set.RelationSubset
	default:
		return set.RelationEqual
	}
}

func requireRanges[T set.Integer](t *testing.T, s set.Set[T], want []set.Range[T]) {
	t.Helper()
	got := s.Ranges()
	if !slices.Equal(got, want) {
		t.Fatalf("Ranges() = %v, want %v", got, want)
	}
	if s.Len() != len(want) || s.IsEmpty() != (len(want) == 0) {
		t.Fatalf("Len/IsEmpty disagree with expected ranges: %v", want)
	}
	var wantMin, wantMax T
	if len(want) != 0 {
		wantMin, wantMax = want[0].Min, want[len(want)-1].Max
	}
	if value, ok := s.Min(); value != wantMin || ok != (len(want) != 0) {
		t.Fatalf("Min() = (%v, %v) for expected ranges %v", value, ok, want)
	}
	if value, ok := s.Max(); value != wantMax || ok != (len(want) != 0) {
		t.Fatalf("Max() = (%v, %v) for expected ranges %v", value, ok, want)
	}
}

func requireRelation[T set.Integer](t *testing.T, left, right set.Set[T], want set.Relation) {
	t.Helper()
	if got := left.Compare(right); got != want {
		t.Fatalf("Compare(%v, %v) = %v, want %v", left, right, got, want)
	}
	isEqual := want == set.RelationEqual
	isSubset := want == set.RelationSubset
	isSuperset := want == set.RelationSuperset
	checks := []struct {
		name string
		got  bool
		want bool
	}{
		{name: "overlap", got: left.Overlaps(right), want: !left.IsEmpty() && !right.IsEmpty() && want != set.RelationDisjoint},
		{name: "equal", got: left.Equal(right), want: isEqual},
		{name: "subset", got: left.IsSubset(right), want: isEqual || isSubset},
		{name: "superset", got: left.IsSuperset(right), want: isEqual || isSuperset},
		{name: "proper subset", got: left.IsProperSubset(right), want: isSubset},
		{name: "proper superset", got: left.IsProperSuperset(right), want: isSuperset},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Fatalf("%s(%v, %v) = %v, want %v", check.name, left, right, check.got, check.want)
		}
	}
}

// requireModel inspects every covered point and the representation, then checks
// membership separately so Contains cannot conceal a malformed stored range.
func requireModel[T set.Integer](t *testing.T, s set.Set[T], want pointModel) {
	t.Helper()
	var got pointModel
	ranges := s.Ranges()
	for i, r := range ranges {
		lo, hi := int(r.Min), int(r.Max)
		if lo < -128 || hi > 127 || lo > hi {
			t.Fatalf("invalid range for bounded model: %v", r)
		}
		if i > 0 && int(ranges[i-1].Max)+1 >= lo {
			t.Fatalf("ranges are not normalized: %v", ranges)
		}
		for value := lo; value <= hi; value++ {
			got[value+128] = true
		}
	}
	if got != want {
		t.Fatalf("ranges %v disagree with independent point model", ranges)
	}
	var wantMin, wantMax T
	var count uint64
	var hasPoints bool
	for i, included := range want {
		value := T(i - 128)
		if s.Contains(value) != included {
			t.Fatalf("Contains(%v) disagrees with point model for %v", value, s)
		}
		if included {
			count++
			if !hasPoints {
				wantMin = value
				hasPoints = true
			}
			wantMax = value
		}
	}
	if n, ok := s.Size(); !ok || n != count {
		t.Fatalf("Size() = %d,%v, want %d", n, ok, count)
	}
	if s.Len() != len(ranges) || s.IsEmpty() == hasPoints {
		t.Fatal("Len/IsEmpty disagree with point model")
	}
	if value, ok := s.Min(); value != wantMin || ok != hasPoints {
		t.Fatal("Min disagrees with point model")
	}
	if value, ok := s.Max(); value != wantMax || ok != hasPoints {
		t.Fatal("Max disagrees with point model")
	}
}

func FuzzSet(f *testing.F) {
	for _, seed := range [][]byte{
		{},
		{0, 0, 0},
		{1, 3, 1},
		{0, 128, 127},
		{0, 128, 128, 1, 127, 127},
		{0, 1, 2, 0, 3, 4, 1, 2, 3},
		{0, 1, 4, 0, 7, 10, 1, 8, 9, 1, 3, 5},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		// Bound work per case while retaining up to 128 arbitrary ranges.
		if len(data) > 384 {
			data = data[:384]
		}
		var lb, rb set.Builder[int8]
		var leftModel, rightModel pointModel
		leftRanges := []set.Range[int8]{}
		rightRanges := []set.Range[int8]{}
		for i := 0; i+2 < len(data); i += 3 {
			lo, hi := int8(data[i+1]), int8(data[i+2])
			r := set.Range[int8]{Min: lo, Max: hi}
			if data[i]&1 == 0 {
				lb.Add(lo, hi)
				leftModel.add(lo, hi)
				leftRanges = append(leftRanges, r)
				continue
			}
			rb.Add(lo, hi)
			rightModel.add(lo, hi)
			rightRanges = append(rightRanges, r)
		}
		left, right := lb.Build(), rb.Build()
		requireModel(t, left, leftModel)
		requireModel(t, right, rightModel)
		requireModel(t, set.New(leftRanges...), leftModel)
		requireModel(t, set.New(rightRanges...), rightModel)
		requireRelation(t, left, right, modelRelation(leftModel, rightModel))
		var unionModel, intersectionModel pointModel
		for i := range unionModel {
			unionModel[i] = leftModel[i] || rightModel[i]
			intersectionModel[i] = leftModel[i] && rightModel[i]
		}
		var differenceModel pointModel
		for i := range differenceModel {
			differenceModel[i] = leftModel[i] && !rightModel[i]
		}
		requireModel(t, left.Difference(right), differenceModel)
		requireTextRoundTrip(t, left)
		union, intersection := left.Union(right), left.Intersection(right)
		requireModel(t, union, unionModel)
		requireModel(t, intersection, intersectionModel)
		valueCopy := left
		snapshot := slices.Collect(left.All())
		iterator := left.All()
		lb.AddSet(right)
		left = lb.Build()
		requireModel(t, left, unionModel)
		lb.AddSet(left)
		left = lb.Build()
		requireModel(t, left, unionModel)
		lb.Reset()
		rb.Reset()
		if err := left.UnmarshalText([]byte("-128-127")); err != nil {
			t.Fatal(err)
		}
		if err := right.UnmarshalText([]byte("-128-127")); err != nil {
			t.Fatal(err)
		}
		requireModel(t, valueCopy, leftModel)
		requireModel(t, union, unionModel)
		requireModel(t, intersection, intersectionModel)
		if got := slices.Collect(iterator); !slices.Equal(got, snapshot) {
			t.Fatalf("snapshot changed after mutation: %v", got)
		}
	})
}

func requireTextRoundTrip[T set.Integer](t *testing.T, s set.Set[T]) {
	t.Helper()
	back, err := set.Parse[T](s.Compact())
	if err != nil || !back.Equal(s) {
		t.Fatalf("text round trip of %v: %v, %v", s, back, err)
	}
}
