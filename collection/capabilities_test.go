package collection_test

import (
	"slices"
	"testing"

	"github.com/gatework/netops/v2/collection"
	"github.com/gatework/netops/v2/evidence"
)

func TestDimensionClosure(t *testing.T) {
	type dims = []evidence.Dimension
	catalog := []collection.Capability{{ID: "b", Requires: dims{"a"}, Optional: dims{"c"}}, {ID: "a"}, {ID: "c"}}
	for _, tc := range []struct{ in, want dims }{{nil, dims{"a", "b", "c"}}, {dims{"b", "a", "b"}, dims{"a", "b"}}, {dims{}, nil}, {dims{"absent"}, nil}} {
		got, err := collection.ResolveDimensions(catalog, tc.in)
		if (err != nil) != (tc.want == nil) || !slices.Equal(tc.want, got) {
			t.Fatalf("%v: got %v %v", tc.in, got, err)
		}
	}
	catalog[1].Requires = dims{"b"}
	if _, err := collection.ResolveDimensions(catalog, dims{"c"}); err == nil {
		t.Fatal("cycle accepted")
	}
}
