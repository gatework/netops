package term

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBatchProgressCancellationPrecedesWorkerCleanup(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var out bytes.Buffer
	p := NewBatchProgress(ctx, &out, true)
	defer p.Close()
	p.Begin("刷新快照", 4)
	a := netip.MustParseAddr("192.0.2.1")
	for i := range 3 {
		p.Start(a)
		if i < 2 {
			p.Finish(a, i == 0)
		}
		a = a.Next()
	}
	cancel()
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		t.Fatal("waiting for SSH workers to close delayed the cancellation summary")
	}
	p.Finish(a.Prev(), false)
	p.Close()
	want := "刷新快照已取消：已成功 1 台，未成功完成 3 台（执行中 1，未开始 1，此前失败 1）。"
	if !strings.Contains(out.String(), want) || strings.Count(out.String(), "已取消") != 1 || strings.Contains(out.String(), "192.0.2.") {
		t.Fatal(out.String())
	}
}

func TestBatchProgressStagesAndIdleCache(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	idle := NewBatchProgress(t.Context(), &out, true)
	idle.Close()
	if out.Len() != 0 {
		t.Fatal(out.String())
	}
	p := NewBatchProgress(t.Context(), &out, true)
	p.Begin("采集备份", 20)
	var wg sync.WaitGroup
	for i := range 20 {
		addr := netip.AddrFrom4([4]byte{192, 0, 2, byte(i + 1)})
		wg.Go(func() { p.Start(addr); p.Finish(addr, true); p.Finish(addr, false) })
	}
	wg.Wait()
	p.Begin("检查", 1)
	a := netip.MustParseAddr("192.0.2.1")
	p.Start(a)
	p.Finish(a, false)
	p.Close()
	for _, want := range []string{"采集备份 0/20", "采集备份 20/20  成功 20  失败 0", "检查 0/1", "检查 1/1  成功 0  失败 1"} {
		if !strings.Contains(out.String(), want) {
			t.Error(out.String())
		}
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Error("terminal escape in redirected output")
	}
}

type shortProgressWriter struct{}

func (shortProgressWriter) Write([]byte) (int, error) { return 0, nil }

func TestBatchProgressDiagnosticError(t *testing.T) {
	t.Parallel()
	p := NewBatchProgress(t.Context(), shortProgressWriter{}, true)
	p.Begin("采集", 1)
	p.Close()
	if !errors.Is(p.Err(), io.ErrShortWrite) {
		t.Fatal(p.Err())
	}
}

func TestBatchProgressSkippedAndUnconfirmed(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	p := NewBatchProgress(ctx, &out, true)
	p.Begin("采集备份", 5)
	a := netip.MustParseAddr("192.0.2.1")
	p.Skip(1)
	p.Start(a)
	p.Unconfirmed(a)
	p.Start(a.Next())
	p.Finish(a.Next(), true)
	p.Start(a.Next().Next())
	cancel()
	p.Close()
	if !strings.Contains(out.String(), "已成功 1 台，未成功完成 4 台（执行中 1，未开始 1，此前失败 0，跳过 1，待核实 1）") {
		t.Fatal(out.String())
	}
}
