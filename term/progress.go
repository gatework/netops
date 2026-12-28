package term

import (
	"context"
	"fmt"
	"io"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	xterm "golang.org/x/term"

	"github.com/gatework/netops/v2/admission"
)

// BatchProgress renders device lifecycle events on a terminal or in a log.
// The owner calls Begin for each phase, Start and Finish for its devices,
// then Close after the last worker. A context cancellation freezes the counts.
type BatchProgress struct {
	snapshot                 func() (admission.Snapshot, bool)
	out                      *progressWriter
	tty                      *os.File
	cancelled                <-chan struct{}
	stop, done               chan struct{}
	once                     sync.Once
	mu                       sync.Mutex
	phase                    string
	total, succeeded, failed int
	skipped, unconfirmed     int
	started                  time.Time
	active                   map[netip.Addr]time.Time
}

// NewBatchProgress stays silent until Begin. Interactive output uses one
// terminal line; redirected output gets periodic newline-delimited updates.
func NewBatchProgress(ctx context.Context, out io.Writer, dumb bool) *BatchProgress {
	p := &BatchProgress{out: &progressWriter{dst: out}, cancelled: ctx.Done(), stop: make(chan struct{}), done: make(chan struct{}), active: make(map[netip.Addr]time.Time)}
	p.snapshot = func() (admission.Snapshot, bool) { return admission.Current(ctx) }
	interval := 10 * time.Second
	if f, ok := out.(*os.File); ok && !dumb && xterm.IsTerminal(int(f.Fd())) {
		p.tty = f
		interval = time.Second
	}
	go p.run(interval)
	return p
}

// Begin completes the preceding phase and displays the new phase's target count.
func (p *BatchProgress) Begin(phase string, total int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.interrupted() {
		return
	}
	p.render(true)
	p.phase, p.total, p.succeeded, p.failed = SingleLine(phase), total, 0, 0
	p.skipped, p.unconfirmed = 0, 0
	clear(p.active)
	p.started = time.Now()
	p.render(false)
}

// Start marks a device in progress.
func (p *BatchProgress) Start(addr netip.Addr) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.interrupted() {
		p.active[addr] = time.Now()
	}
}

// Finish records one started device's outcome. Late events after an
// interruption leave the cancellation summary unchanged.
func (p *BatchProgress) Finish(addr netip.Addr, success bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, started := p.active[addr]; !started || p.interrupted() {
		return
	}
	delete(p.active, addr)
	if success {
		p.succeeded++
	} else {
		p.failed++
	}
}

// Skip counts planned devices that will receive no Start event, for example
// targets excluded by the collector's preflight.
func (p *BatchProgress) Skip(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.interrupted() && n > 0 {
		p.skipped += min(n, max(0, p.total-p.completed()-len(p.active)))
	}
}

// Unconfirmed ends a device whose operation returned without evidence of
// success or definite failure. A backup may need this after device I/O.
func (p *BatchProgress) Unconfirmed(addr netip.Addr) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, started := p.active[addr]; !started || p.interrupted() {
		return
	}
	delete(p.active, addr)
	p.unconfirmed++
}

// Close prints the final frame and waits until all progress writes have stopped.
func (p *BatchProgress) Close() {
	p.once.Do(func() { close(p.stop) })
	<-p.done
}

// Err returns the first progress output error. Call it after Close to include
// the last frame when diagnostic output is part of the command's contract.
func (p *BatchProgress) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out.err
}

func (p *BatchProgress) run(interval time.Duration) {
	defer close(p.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.cancelled:
			p.renderFinal()
			return
		case <-p.stop:
			p.renderFinal()
			return
		case <-ticker.C:
			p.mu.Lock()
			if !p.interrupted() {
				p.render(false)
			}
			p.mu.Unlock()
		}
	}
}

func (p *BatchProgress) interrupted() bool {
	select {
	case <-p.cancelled:
		return true
	default:
		return false
	}
}

func (p *BatchProgress) renderFinal() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.interrupted() {
		p.render(true)
		return
	}
	if p.phase == "" {
		return
	}
	if p.tty != nil {
		fmt.Fprint(p.out, "\r\x1b[2K")
	}
	fmt.Fprintf(p.out, "%s已取消：已成功 %d 台，未成功完成 %d 台（执行中 %d，未开始 %d，此前失败 %d%s）。\n", p.phase, p.succeeded, p.total-p.succeeded, len(p.active), p.total-len(p.active)-p.completed(), p.failed, p.otherOutcomes("，"))
}

// render is called with mu held.
func (p *BatchProgress) render(final bool) {
	if p.phase == "" {
		return
	}
	line := fmt.Sprintf("%s %d/%d  成功 %d  失败 %d%s", p.phase, p.completed(), p.total, p.succeeded, p.failed, p.otherOutcomes("  "))
	detail := fmt.Sprintf("进行中 %d", len(p.active))
	if p.snapshot != nil {
		if s, ok := p.snapshot(); ok {
			detail = fmt.Sprintf("等待 %d  占用 %d/%d  已登录 %d  等回显 %d  持久化 %d  任务 %d  已发命令 %d", s.Waiting, s.Active, s.Parallel, s.Online, s.InFlight, s.Persisting, len(p.active), s.Commands)
		}
	}
	line += fmt.Sprintf("  %s  耗时 %s", detail, time.Since(p.started).Truncate(time.Second))
	var oldest time.Time
	var host netip.Addr
	for addr, started := range p.active {
		if oldest.IsZero() || started.Before(oldest) {
			oldest, host = started, addr
		}
	}
	if host.IsValid() {
		line += fmt.Sprintf("  %s (%s)", host, time.Since(oldest).Truncate(time.Second))
	}
	if p.tty == nil {
		fmt.Fprintln(p.out, line)
		return
	}
	if width, _, err := xterm.GetSize(int(p.tty.Fd())); err == nil && width > 1 {
		line = ansi.Truncate(line, width-1, "")
	}
	fmt.Fprint(p.out, "\r\x1b[2K", line)
	if final {
		fmt.Fprintln(p.out)
	}
}

func (p *BatchProgress) completed() int { return p.succeeded + p.failed + p.skipped + p.unconfirmed }

func (p *BatchProgress) otherOutcomes(separator string) string {
	var s string
	if p.skipped > 0 {
		s = fmt.Sprintf("%s跳过 %d", separator, p.skipped)
	}
	if p.unconfirmed > 0 {
		s += fmt.Sprintf("%s待核实 %d", separator, p.unconfirmed)
	}
	return s
}

// progressWriter is used only while the BatchProgress mutex is held.
type progressWriter struct {
	dst io.Writer
	err error
}

func (w *progressWriter) Write(b []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.dst.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}
