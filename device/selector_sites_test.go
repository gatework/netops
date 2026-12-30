package device

import "testing"

func TestSelectorWithSitesKeepsOriginalConstraints(t *testing.T) {
	t.Parallel()
	original, err := ParseSelection([]string{"site=east", "site=west,role=leaf"}, []string{"id=hidden"})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"west", "lab,site=east"}
	west := original.WithSites(names...)
	names[0] = "east"
	leaf := Device{ID: "leaf", Site: "west", Role: "leaf"}
	east := Device{ID: "edge", Site: "east"}
	if west.Empty() || !west.Match(leaf) || !west.MayMatchKnown(leaf) || west.Match(east) || west.MayMatchKnown(east) || !original.Match(east) {
		t.Fatal("site filtering changed existing or original selection")
	}
	if !west.MayMatchKnown(Device{}) || west.Match(Device{Site: "west", Role: "spine"}) || west.Match(Device{Site: "west", Role: "leaf", ID: "hidden"}) {
		t.Fatal("lost inclusion or exclusion")
	}
	if west.WithSites("east").Match(leaf) || !west.WithSites("west").Match(leaf) || west.WithSites().Match(leaf) {
		t.Fatal("repeated calls must narrow site scope")
	}
	bare := Selector{}.WithSites("lab,site=east")
	if bare.Empty() || bare.Match(east) || !bare.Match(Device{Site: "lab,site=east"}) || bare.Match(Device{}) || bare.String() == "" {
		t.Fatal("sites must be matched literally")
	}
}
