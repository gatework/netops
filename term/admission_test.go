package term_test

import (
	"bytes"
	"net/netip"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/admission"
	"github.com/gatework/netops/v2/term"
)

func TestLiveProgressDistinguishesQueuedLoginsAndCommands(t *testing.T) {
	t.Parallel()
	ctx, finish, err := admission.Begin(t.Context(), admission.Config{Dir: t.TempDir(), Module: "fabric", MaxParallel: 50, ModuleParallel: 20, Parallel: 20})
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	var out bytes.Buffer
	p := term.NewBatchProgress(ctx, &out, true)
	defer p.Close()
	p.Begin("采集", 3)
	addr := netip.MustParseAddr("192.0.2.1")
	for range 3 {
		p.Start(addr)
		addr = addr.Next()
	}
	endWait := admission.Waiting(ctx)
	defer endWait()
	for i := range 2 {
		permit, err := admission.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer permit.Release()
		if i == 0 {
			permit.Ready()
			done := permit.CommandSent()
			defer done()
		}
	}
	p.Close()
	for _, want := range []string{"等待 1", "占用 2/20", "已登录 1", "等回显 1", "任务 3", "已发命令 1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
}
