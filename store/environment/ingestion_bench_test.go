package environment_test

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/store/environment"
)

// BenchmarkAttestProjection compares the proof handoff only. Both paths still
// require transaction-side verification before storing any command body.
func BenchmarkAttestProjection(b *testing.B) {
	d := device.Device{ID: "leaf", Mgmt: netip.MustParseAddr("192.0.2.1"), Platform: "nxos"}
	o := capture.Output{Command: "table", Raw: strings.Repeat("0123456789abcdef", 1<<16), RecordedAt: time.Now().UTC()}
	c := capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{o}}
	cmd := cache.CommandReceipt{Command: o.Command, ObservedAt: o.RecordedAt, Source: cache.SourceCollected, Digest: o.Digest()}
	r := cache.Receipt{Device: d, Source: cmd.Source, Dimensions: []cache.DimensionReceipt{cache.SummarizeCommands("table", []cache.CommandReceipt{cmd})}}
	for _, mode := range []string{"rematch", "aligned"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(o.Raw)))
			for b.Loop() {
				m, proofs, err := environment.AttestCommands(r, c)
				if err == nil && mode == "rematch" {
					proofs, err = environment.MatchCommands(m.Receipt, m.Capture)
				}
				if err != nil || len(proofs) != 1 || proofs[0].Digest != cmd.Digest {
					b.Fatal(err)
				}
			}
		})
	}
}
