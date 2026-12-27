package term_test

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/term"
)

func TestSanitize(t *testing.T) {
	t.Parallel()
	if got := term.Sanitize("ap1\x1b[2Jx\u202e"); got != `ap1\u001b[2Jx\u202e` {
		t.Errorf("Sanitize = %q", got)
	}
}

func TestShellCommandPreservesArgumentBoundaries(t *testing.T) {
	got := term.ShellCommand([]string{"wireless", "--select=site=north hall", "operator's room", ""})
	want := `wireless '--select=site=north hall' 'operator'"'"'s room' ''`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTableOwnsLineBreaks(t *testing.T) {
	t.Parallel()
	labels := []string{"设备", "状态\n详情"}
	table := term.NewTable(labels...)
	labels[1] = "mutated"
	table.Add("楼层\t一", "up\r\nnext\u2028last")
	var out strings.Builder
	if _, err := table.Render(&out, 0); err != nil {
		t.Fatal(err)
	}
	want := "设备          状态\\u000a详情\n楼层\\u0009一  up\\u000d\\u000anext\\u2028last\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestConfirmContextInterruptsPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cancellation uses console input")
	}
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	p := term.Prompt{In: input, Out: io.Discard, Interactive: true}
	if err := p.ConfirmContext(ctx, "confirm", "yes", false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("confirmation: %v", err)
	}
}

func TestConfirm(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	p := term.Prompt{In: strings.NewReader("KICK 1\n"), Out: &out, Interactive: true}
	if err := p.Confirm("kick one client", "KICK 1", false); err != nil {
		t.Error(err)
	}
	p.In = strings.NewReader("yes\n")
	if err := p.Confirm("kick", "KICK 1", false); !errors.Is(err, term.ErrAborted) {
		t.Error("wrong answer accepted")
	}
	if err := (term.Prompt{}).Confirm("kick", "KICK 1", false); !errors.Is(err, term.ErrAborted) {
		t.Error("non-interactive confirm without --yes accepted")
	}
}

func ExampleTable() {
	t := term.NewTable("AP", "状态", "终端")
	t.Add("ap-01", "运行", "12")
	t.Add("ap-02", "", "0")
	_, _ = t.Render(os.Stdout, 0)
	// Output:
	// AP     状态  终端
	// ap-01  运行  12
	// ap-02  -     0
}

func TestRunQuietWithRedirectedInput(t *testing.T) {
	t.Parallel()
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	for _, input := range []*os.File{devNull, r} {
		var stderr strings.Builder
		got := term.RunQuiet(t.Context(), input, &stderr, func(context.Context) int { return 7 })
		if got != 7 || stderr.Len() != 0 {
			t.Errorf("%s: exit %d, stderr %q", input.Name(), got, stderr.String())
		}
	}
}
