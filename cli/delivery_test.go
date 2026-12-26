package cli_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/gatework/netops/cli"
	"github.com/gatework/netops/term"
)

type failingWriter struct{ writes int }

func (w *failingWriter) Write(p []byte) (int, error) {
	w.writes--
	if w.writes == 0 {
		return len(p) - 1, nil
	}
	if w.writes < 0 {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func TestReceiptLoss(t *testing.T) {
	for _, tc := range []struct {
		name                string
		sent                bool
		initial, fail, want int
	}{
		{"read", false, 0, 1, 1}, {"lost text", true, 0, 1, 4}, {"lost JSON footer", true, 0, 2, 4}, {"uncertain", false, 4, 2, 4}, {"intact", true, 0, 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var diag bytes.Buffer
			d := cli.NewDelivery(&failingWriter{tc.fail}, &diag)
			if tc.sent {
				d.Sent("unit-1")
			}
			if tc.fail == 1 {
				_, _ = d.Output.Write([]byte("text"))
			} else if err := d.Output.WriteDocument(term.Document{Schema: "test.v1", Result: true}); err != nil {
				t.Fatal(err)
			}
			code := tc.initial
			d.Finish(&code)
			if code != tc.want || strings.Contains(diag.String(), "unit-1") != (tc.sent && code == 4) {
				t.Fatal(code, diag.String())
			}
		})
	}
}
