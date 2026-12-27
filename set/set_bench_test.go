package set_test

import (
	"strconv"
	"testing"

	"github.com/gatework/netops/v2/set"
)

func BenchmarkSet(b *testing.B) {
	for _, n := range []int{1, 8, 64, 1024, 10_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			rs := make([]set.Range[uint32], n)
			cuts := make([]set.Range[uint32], n)
			for i := range n {
				lo := uint32(i) * 8
				rs[i] = set.Range[uint32]{Min: lo, Max: lo + 4}
				cuts[i] = set.Range[uint32]{Min: lo + 2, Max: lo + 6}
			}
			a, c := set.New(rs...), set.New(cuts...)
			equal := set.New(rs...)
			cover := set.New(set.Range[uint32]{Min: 0, Max: uint32(n) * 8})
			miss := set.New(set.Range[uint32]{Min: uint32(n) * 8, Max: uint32(n) * 8})
			b.Run("New", func(b *testing.B) {
				for b.Loop() {
					set.New(rs...)
				}
			})
			b.Run("Contains", func(b *testing.B) {
				for b.Loop() {
					a.Contains(uint32(n)*8 - 4)
				}
			})
			b.Run("Equal", func(b *testing.B) {
				for b.Loop() {
					a.Compare(equal)
				}
			})
			b.Run("Superset", func(b *testing.B) {
				for b.Loop() {
					cover.IsSuperset(a)
				}
			})
			b.Run("Partial", func(b *testing.B) {
				for b.Loop() {
					a.Compare(c)
				}
			})
			b.Run("Disjoint", func(b *testing.B) {
				for b.Loop() {
					a.Compare(miss)
				}
			})
			b.Run("Union", func(b *testing.B) {
				for b.Loop() {
					a.Union(c)
				}
			})
			b.Run("Intersection", func(b *testing.B) {
				for b.Loop() {
					a.Intersection(c)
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

func BenchmarkBuild(b *testing.B) {
	for _, n := range []int{1, 8, 64, 1024, 10_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			for b.Loop() {
				var builder set.Builder[uint32]
				for i := range uint32(n) {
					builder.Add(i*2, i*2)
				}
				builder.Build()
			}
		})
	}
}
