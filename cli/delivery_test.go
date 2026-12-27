package cli_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/term"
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
		{"read", false, 0, 1, 1}, {"lost text", true, 0, 1, 4}, {"lost JSON result", true, 0, 1, 4}, {"uncertain", false, 4, 2, 4}, {"intact", true, 0, 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var diag bytes.Buffer
			d := cli.NewDelivery(&failingWriter{tc.fail}, &diag)
			if tc.sent {
				d.Sent("unit-1")
			}
			if tc.fail == 1 && tc.name != "lost JSON result" {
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

func TestPanicDiscardsPrivateResult(t *testing.T) {
	t.Parallel()
	for _, sent := range []bool{false, true} {
		var out, diag bytes.Buffer
		d := cli.NewDelivery(&out, &diag)
		d.Output.Failure("demo.test.v1", term.Issue{})
		if err := d.Output.WriteDocument(term.Document{Schema: "demo.test.v1", Result: "private"}); err != nil {
			t.Fatal(err)
		}
		expected := term.ExitError
		if sent {
			d.Sent("demo")
			expected = term.ExitUndecided
		}
		got := func() (code int) { defer d.Finish(&code); panic("private") }()
		if got != expected || !strings.Contains(out.String(), "internal_error") || strings.Contains(out.String()+diag.String(), "private") {
			t.Fatalf("sent=%t exit=%d %s %s", sent, got, out.String(), diag.String())
		}
	}
}

type privateWriteError struct{}

func (privateWriteError) Write([]byte) (int, error) {
	return 0, errors.New("private destination details")
}

func TestDeferredOutputFailureHasSinglePublicDiagnostic(t *testing.T) {
	t.Parallel()
	for _, dst := range []io.Writer{&failingWriter{writes: 1}, privateWriteError{}} {
		var diag bytes.Buffer
		d := cli.NewDelivery(dst, &diag)
		if err := d.Output.WriteDocument(term.Document{Schema: "fixture.read.v1", Result: true}); err != nil {
			t.Fatal(err)
		}
		code := term.ExitOK
		d.Finish(&code)
		if code != term.ExitError || !d.Output.DeliveryFailed() || d.Output.FinalStatus() != "ok" || diag.String() != "operation_failed\n" {
			t.Fatal(code, diag.String())
		}
	}
}
