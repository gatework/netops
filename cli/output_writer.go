package cli

import (
	"io"
	"sync"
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

// Err returns the first failure observed by Write.
func (w *OutputWriter) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}
