package set_test

import (
	"fmt"

	"github.com/gatework/netops/v2/set"
)

func Example() {
	var b set.Builder[uint16]
	b.Add(80, 80)
	b.Add(443, 443)
	b.Add(8080, 8082)
	b.Add(8083, 8085)

	ports := b.Build()
	allowed := set.New(set.Range[uint16]{Min: 440, Max: 450})
	fmt.Println(ports)
	fmt.Println(ports.Contains(443))
	fmt.Println(ports.Intersection(allowed))
	fmt.Println(ports.Len())
	// Output:
	// {[80,80], [443,443], [8080,8085]}
	// true
	// {[443,443]}
	// 3
}

func ExampleSet_All() {
	numbers := set.New(set.Range[int]{Min: -2, Max: 0}, set.Range[int]{Min: 4, Max: 5})
	snapshot := numbers.All()
	numbers = numbers.Union(set.New(set.Range[int]{Min: 1, Max: 3}))
	for r := range snapshot {
		fmt.Println(r.Min, r.Max)
	}
	fmt.Println(numbers)
	// Output:
	// -2 0
	// 4 5
	// {[-2,5]}
}

func ExampleSet_Union() {
	original := set.New(set.Range[int]{Min: 1, Max: 4})
	combined := original.Union(set.New(set.Range[int]{Min: 5, Max: 8}))
	fmt.Println(original)
	fmt.Println(combined)
	// Output:
	// {[1,4]}
	// {[1,8]}
}

func ExampleParse() {
	vlans, err := set.Parse[uint16]("10-20,30,15-25")
	if err != nil {
		fmt.Println(err)
		return
	}
	used := set.New(set.Range[uint16]{Min: 12, Max: 14})
	fmt.Println(vlans.Compact())
	fmt.Println(vlans.Difference(used).Compact())
	// Output:
	// 10-25,30
	// 10-11,15-25,30
}
