package ops_test

import (
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/ops"
)

type portProbes struct{}

func (portProbes) ProbeCommands(device.Device, []evidence.Dimension) []string {
	return []string{"interfaces", "counters", "interfaces"}
}

func TestMultiCommandFreshness(t *testing.T) {
	d := device.Device{}
	dims := []evidence.Dimension{"ports"}
	if got := ops.Commands(portProbes{}, d, dims); !slices.Equal(got, []string{"interfaces", "counters"}) {
		t.Fatalf("command order %v", got)
	}
	at := time.Unix(100, 0)
	c := capture.Capture{Outputs: []capture.Output{{Command: "interfaces", RecordedAt: at}}}
	if _, ok := ops.Recorded(portProbes{}, d, c, dims)["ports"]; ok {
		t.Fatal("missing counters marked fresh")
	}
	c.Outputs = append(c.Outputs, capture.Output{Command: "counters", RecordedAt: at.Add(time.Minute)})
	if got := ops.Recorded(portProbes{}, d, c, dims)["ports"]; !got.Equal(at) {
		t.Fatalf("freshness timestamp %v, want %v", got, at)
	}
}
