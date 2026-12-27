package evidence_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/evidence"
)

func TestDigestStringMatchesBytes(t *testing.T) {
	t.Parallel()
	data := strings.Repeat("\x00\xff\r\n", (1<<18)+2)
	for _, size := range []int{0, 1, 31, 32, 33, 63, 64, 65, 4095, 4096, 4097, 32767, 32768, 32769, 1<<20 + 7} {
		s := data[:size]
		if got, want := evidence.DigestString(s), evidence.DigestOf([]byte(s)); got != want {
			t.Errorf("len=%d got %q want %q", size, got, want)
		}
	}
}

func BenchmarkDigestString(b *testing.B) {
	for _, size := range []int{32, 512, 1 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s := strings.Repeat("x", size)
			b.ReportAllocs()
			b.SetBytes(int64(size))
			for b.Loop() {
				evidence.DigestString(s)
			}
		})
	}
}
