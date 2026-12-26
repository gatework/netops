package recording

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"slices"
	"time"
	"unicode/utf8"
)

// Session consumes one ordered stream. Its caller serializes all calls
// and closes it after the last redaction flush.
type Session struct {
	streams  []*stream
	required bool
	err      error
}

type stream struct {
	out       io.WriteCloser
	buf       *bufio.Writer
	format    string
	start     time.Time
	remaining int64
	stopped   bool
	pending   [2][]byte
	lineOpen  bool
	sent      bool
}

// Received records bytes delivered by the redacted receiver.
func (s *Session) Received(p []byte) error { return s.write(false, p) }

// Sent records redacted bytes offered to the sender, before transport I/O.
func (s *Session) Sent(p []byte) error { return s.write(true, p) }

// Close flushes and closes each output once, including after a write error.
func (s *Session) Close() error {
	for _, w := range s.streams {
		if w.finish() != nil && s.required {
			s.err = ErrWrite
		}
	}
	s.streams = nil
	return s.err
}

func (c settings) open(open sink, label string, started time.Time) (*Session, error) {
	s := &Session{required: c.required}
	id := rand.Text()
	for _, format := range c.formats {
		out, err := open(id, label, format, started)
		if err == nil {
			w := &stream{out: out, format: format, start: started, remaining: c.limit}
			if !c.required {
				w.buf = bufio.NewWriterSize(out, 32<<10)
			}
			s.streams = append(s.streams, w)
			err = w.header(label)
			if err != nil {
				w.stopped = true
			}
		}
		if err != nil && c.required {
			_ = s.Close()
			return nil, ErrWrite
		}
	}
	return s, nil
}

func (s *Session) write(sent bool, p []byte) error {
	if s.err != nil || len(p) == 0 {
		return s.err
	}
	at := time.Now()
	for _, w := range s.streams {
		if !w.stopped && w.write(sent, p, at) != nil {
			w.stopped = true
			if s.required {
				s.err = ErrWrite
				break
			}
		}
	}
	return s.err
}

func (w *stream) header(label string) error {
	switch w.format {
	case "cast":
		return w.json(map[string]any{"version": 2, "width": 80, "height": 24, "timestamp": w.start.Unix(), "title": label, "env": map[string]string{"TERM": "xterm"}})
	case "jsonl":
		return w.json(map[string]any{"time": w.start, "msg": "open"})
	}
	return nil
}

func (w *stream) write(sent bool, p []byte, at time.Time) error {
	switch w.format {
	case "cast":
		index := 0
		if sent {
			index = 1
		}
		data := p
		if len(w.pending[index]) > 0 {
			data = slices.Concat(w.pending[index], p)
		}
		n := len(data)
		for i := max(0, n-utf8.UTFMax+1); i < n; i++ {
			if utf8.RuneStart(data[i]) && !utf8.FullRune(data[i:]) {
				n = i
				break
			}
		}
		w.pending[index] = bytes.Clone(data[n:])
		if n > 0 {
			return w.event(sent, data[:n], at)
		}
	case "jsonl":
		direction := "receive"
		if sent {
			direction = "send"
		}
		return w.json(map[string]any{"time": at, "msg": direction, "bytes": len(p)})
	case "log":
		return w.lines(sent, p, at)
	}
	return nil
}

func (w *stream) lines(sent bool, p []byte, at time.Time) error {
	marker := " << "
	if sent {
		marker = " >> "
	}
	stamp := at.Format("2006-01-02T15:04:05.000Z07:00") + marker
	var b bytes.Buffer
	if w.lineOpen && w.sent != sent {
		b.WriteByte('\n')
		w.lineOpen = false
	}
	w.sent = sent
	for len(p) > 0 {
		if !w.lineOpen {
			b.WriteString(stamp)
		}
		var part []byte
		var done bool
		part, p, done = bytes.Cut(p, []byte{'\n'})
		if done {
			part = bytes.TrimSuffix(part, []byte{'\r'})
		}
		b.Write(part)
		if done {
			b.WriteByte('\n')
		}
		w.lineOpen = !done
	}
	return w.emit(b.Bytes())
}

func (w *stream) event(sent bool, data []byte, at time.Time) error {
	code := "o"
	if sent {
		code = "i"
	}
	return w.json([3]any{at.Sub(w.start).Seconds(), code, string(data)})
}

func (w *stream) json(value any) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return w.emit(append(line, '\n'))
}

func (w *stream) emit(data []byte) error {
	if w.stopped {
		return nil
	}
	marker := "\n--- recording truncated: size limit ---\n"
	switch w.format {
	case "cast":
		marker = "[0,\"m\",\"recording truncated: size limit\"]\n"
	case "jsonl":
		marker = "{\"msg\":\"recording truncated: size limit\"}\n"
	}
	if int64(len(data)+len(marker)) > w.remaining {
		w.stopped = true
		data = []byte(marker)
	}
	w.remaining -= int64(len(data))
	var dest io.Writer = w.out
	if w.buf != nil {
		dest = w.buf
	}
	n, err := dest.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func (w *stream) finish() error {
	at := time.Now()
	var err error
	if !w.stopped {
		if w.format == "jsonl" {
			err = w.json(map[string]any{"time": at, "msg": "close"})
		}
		for i, p := range w.pending {
			if err == nil && len(p) > 0 {
				err = w.event(i == 1, p, at)
			}
		}
	}
	if w.buf != nil && w.buf.Flush() != nil {
		err = ErrWrite
	}
	if w.out.Close() != nil {
		err = ErrWrite
	}
	return err
}
