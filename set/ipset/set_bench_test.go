package ipset_test

import (
	"net/netip"
	"strconv"
	"testing"

	"github.com/gatework/netops/v2/set/ipset"
)

func BenchmarkSet(b *testing.B) {
	for _, n := range []int{1, 8, 64, 1024, 10_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			var input, cuts ipset.Builder
			prefixes := make([]netip.Prefix, n)
			for i := range n {
				lo := netip.AddrFrom16([16]byte{0x20, 1, 0xd, 0xb8, 13: byte(i >> 8), 14: byte(i)})
				prefixes[i] = netip.PrefixFrom(lo, 125)
				input.AddPrefix(prefixes[i])
				cuts.AddRange(lo.Next(), lo.Next().Next())
			}
			a, err := input.Build()
			if err != nil {
				b.Fatal(err)
			}
			c, err := cuts.Build()
			if err != nil {
				b.Fatal(err)
			}
			last, _ := a.Max()
			p := netip.PrefixFrom(last, 126)
			miss := mustParse(b, "192.0.2.99")
			partial := c.Union(miss)
			b.Run("Build", func(b *testing.B) {
				for b.Loop() {
					var builder ipset.Builder
					for _, p := range prefixes {
						builder.AddPrefix(p)
					}
					builder.Build()
				}
			})
			b.Run("Contains", func(b *testing.B) {
				for b.Loop() {
					a.Contains(last)
				}
			})
			b.Run("Prefix", func(b *testing.B) {
				for b.Loop() {
					a.ContainsPrefix(p)
				}
			})
			b.Run("OverlapsPrefix", func(b *testing.B) {
				for b.Loop() {
					a.OverlapsPrefix(p)
				}
			})
			b.Run("Superset", func(b *testing.B) {
				for b.Loop() {
					a.IsSuperset(c)
				}
			})
			b.Run("Partial", func(b *testing.B) {
				for b.Loop() {
					a.Compare(partial)
				}
			})
			b.Run("Disjoint", func(b *testing.B) {
				for b.Loop() {
					a.Overlaps(miss)
				}
			})
			b.Run("Union", func(b *testing.B) {
				for b.Loop() {
					a.Union(partial)
				}
			})
			b.Run("Intersection", func(b *testing.B) {
				for b.Loop() {
					a.Intersection(partial)
				}
			})
			b.Run("Difference", func(b *testing.B) {
				for b.Loop() {
					a.Difference(c)
				}
			})
		})
	}
}
