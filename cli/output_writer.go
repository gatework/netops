package cli

import (
	"errors"
	"io"
	"sync"

	"github.com/gatework/netops/v2/term"
)

// OutputWriter remembers the first output failure, including a short write.
// This lets the command boundary report errors from help and table renderers.
// The zero value is closed.
type OutputWriter struct {
	mu  sync.Mutex
	out io.Writer
	err error
}

// CheckedWriter wraps the output of one command invocation.
func CheckedWriter(out io.Writer) *OutputWriter {
	if checked, ok := out.(*OutputWriter); ok && checked != nil {
		return checked
	}
	return &OutputWriter{out: out}
}

// Write forwards p until the first failure.
func (w *OutputWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.out == nil {
		w.err = io.ErrClosedPipe
	}
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.out.Write(p)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}

// WriteDocument preserves final-outcome reporting when Cobra wraps stdout.
func (w *OutputWriter) WriteDocument(d term.Document) error {
	if out, ok := w.out.(term.DocumentWriter); ok {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.err == nil {
			w.err = out.WriteDocument(d)
		}
		return w.err
	}
	// A plain destination still receives the same short-write checks as text.
	return term.WriteJSON(struct{ io.Writer }{w}, d)
}

// WriteOutcome preserves the native result channel through Cobra wrappers.
func (w *OutputWriter) WriteOutcome(doc map[string]any) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.out == nil {
		w.err = io.ErrClosedPipe
	}
	if w.err == nil {
		err := term.WriteOutcome(w.out, doc)
		if errors.Is(err, term.ErrResultLimit) {
			return err
		}
		w.err = err
	}
	return w.err
}

// Err returns the first failure observed by Write.
func (w *OutputWriter) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}
