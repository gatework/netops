package ipset_test

import (
	"fmt"

	"github.com/gatework/netops/v2/set/ipset"
)

func ExampleSet_Difference() {
	have, err := ipset.Parse("192.0.2.0/25")
	if err != nil {
		fmt.Println(err)
		return
	}
	want, err := ipset.Parse("192.0.2.64-192.0.2.191")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(have.Compare(want))
	fmt.Println(have.Intersection(want))
	fmt.Println(want.Difference(have))
	// Output:
	// overlap
	// 192.0.2.64/26
	// 192.0.2.128/26
}
