package snapshot_test

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/store/snapshot"
)

// BenchmarkWriteStagedSnapshot covers 32 commands per device including all
// durability barriers. Network latency and SQLite generation reads are excluded.
func BenchmarkWriteStagedSnapshot(b *testing.B) {
	c := capture.Capture{Host: netip.MustParseAddr("192.0.2.7"), Prompt: "unit#"}
	payload := strings.Repeat("synthetic row\n", 600)
	for i := range 32 {
		c.Outputs = append(c.Outputs, capture.Output{Command: fmt.Sprintf("show table %d", i), RecordedAt: time.Unix(123, 0), Raw: payload})
	}
	dir := filepath.Join(b.TempDir(), c.Host.String())
	b.ReportAllocs()
	b.SetBytes(int64(len(payload) * len(c.Outputs)))
	for b.Loop() {
		if err := snapshot.WriteDir(b.Context(), dir, c); err != nil {
			b.Fatal(err)
		}
	}
}
