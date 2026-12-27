package snapshot_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/store/snapshot"
)

func BenchmarkReadSnapshotOutput(b *testing.B) {
	for _, size := range []int{512, 1 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			dir := filepath.Join(b.TempDir(), "192.0.2.1")
			if err := os.Mkdir(dir, 0o700); err != nil {
				b.Fatal(err)
			}
			body := strings.Repeat("x", size)
			meta := fmt.Sprintf(`{"command":"clock","success":true,"bytes":%d,"sha256":%q}`, size, sha(body))
			for ext, data := range map[string]string{".json": meta, ".txt": body} {
				if err := os.WriteFile(filepath.Join(dir, "01-clock"+ext), []byte(data), 0o600); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.SetBytes(int64(size))
			ctx := b.Context()
			for b.Loop() {
				c, err := snapshot.ReadDir(ctx, dir)
				if err != nil || len(c.Outputs) != 1 || len(c.Outputs[0].Raw) != size {
					b.Fatal("snapshot read", err)
				}
			}
		})
	}
}
