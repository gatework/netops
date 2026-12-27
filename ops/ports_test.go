package ops_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/ops"
)

func TestCommandsPreservesFirstOccurrenceAndNil(t *testing.T) {
	t.Parallel()
	p := ops.ProbeTable{"first": "show a", "duplicate": "show a", "last": "show b"}
	dims := []evidence.Dimension{"missing", "last", "first", "duplicate", "last"}
	if got := ops.Commands(p, device.Device{}, dims); !slices.Equal(got, []string{"show b", "show a"}) {
		t.Fatalf("commands out of order: %v", got)
	}
	if got := ops.Commands(p, device.Device{}, dims[:1]); got != nil {
		t.Fatalf("empty selection returned %#v", got)
	}
}

func BenchmarkCommands(b *testing.B) {
	for _, n := range []int{4, 64} {
		b.Run(fmt.Sprintf("dims=%d", n), func(b *testing.B) {
			p := make(ops.ProbeTable, n)
			dims := make([]evidence.Dimension, n)
			for i := range dims {
				dims[i] = evidence.Dimension(fmt.Sprint(i))
				p[dims[i]] = fmt.Sprintf("show %d", i%(n*3/4))
			}
			b.ReportAllocs()
			for b.Loop() {
				ops.Commands(p, device.Device{}, dims)
			}
		})
	}
}
