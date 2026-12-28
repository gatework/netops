package admission_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/admission"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/disk"
)

func config(dir string) admission.Config {
	return admission.Config{Dir: dir, Module: "wireless", Publication: "wireless", MaxParallel: 3, ModuleParallel: 1, Parallel: 1}
}

func start(t *testing.T, c admission.Config) (context.Context, func()) {
	t.Helper()
	ctx, finish, err := admission.Begin(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(finish)
	return ctx, finish
}

func take(ctx context.Context, t *testing.T) *admission.Permit {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	p, err := admission.Acquire(ctx)
	if err != nil || p == nil {
		t.Fatal("permit", err)
	}
	t.Cleanup(p.Release)
	return p
}

func busy(ctx context.Context, t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	p, err := admission.Acquire(ctx)
	if p != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected permit %v, %v", p, err)
	}
}

func TestSharedLimitsAndOverrides(t *testing.T) {
	t.Parallel()
	cfg := config(t.TempDir())
	cfg.Publication = ""
	first, _ := start(t, cfg)
	a := take(first, t)
	a.Ready()
	second, _ := start(t, cfg)
	busy(second, t) // shared default
	cfg.Parallel = 2
	wider, _ := start(t, cfg)
	b := take(wider, t)
	busy(wider, t)
	cfg.Module = "fabric"
	other, _ := start(t, cfg)
	c := take(other, t)
	busy(other, t) // environment saturated
	a.Release()
	a.Release()
	d := take(second, t)
	b.Release()
	e := take(other, t)
	d.Release()
	busy(other, t) // command limit even with free environment and module
	e.Release()
	c.Release()
	s, ok := admission.Current(other)
	if !ok || s.Active != 0 || s.Online != 0 || s.Waiting != 0 || s.Peak != 2 {
		t.Errorf("bad counters %+v", s)
	}
}

func TestCooperativeCancellation(t *testing.T) {
	t.Parallel()
	cfg := config(t.TempDir())
	ctx, finish := start(t, cfg)
	p := take(ctx, t)
	list, err := admission.List(t.Context(), cfg.Dir)
	if err != nil || len(list) != 1 || list[0].State != "running" {
		t.Fatal(list, err)
	}
	id := list[0].JobID
	if err := admission.Cancel(t.Context(), cfg.Dir, id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("cancel timed out")
	}
	if _, err := admission.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("new reservation after cancel: %v", err)
	}
	p.Release()
	finish()
	s, err := admission.Show(t.Context(), cfg.Dir, id)
	if err != nil || s.State != "cancelled" || s.Peak != 1 || s.Active != 0 {
		t.Error(s, err)
	}
	if err := admission.Cancel(t.Context(), cfg.Dir, id); failure.Reason(err) != "not_running" {
		t.Errorf("cancel finished job: %v", err)
	}
}

func TestOwnerCrash(t *testing.T) {
	t.Parallel()
	const child = "ADMISSION_TEST_CHILD"
	if dir := os.Getenv(child); dir != "" {
		ctx, _ := start(t, config(dir))
		take(ctx, t)
		s, _ := admission.Current(ctx)
		fmt.Println(s.JobID)
		<-ctx.Done()
		return
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOwnerCrash$")
	cmd.Env = append(os.Environ(), child+"="+dir)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	scan := bufio.NewScanner(pipe)
	if !scan.Scan() {
		t.Fatalf("child did not start: %v", scan.Err())
	}
	id := scan.Text()
	cfg := config(dir)
	if _, _, err := admission.Begin(ctx, cfg); failure.Reason(err) != "publication_conflict" {
		t.Fatal("publication not protected", err)
	}
	cfg.Publication = ""
	waiter, _ := start(t, cfg)
	busy(waiter, t)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("unexpected normal exit")
	}
	restarted, _ := start(t, config(dir))
	take(restarted, t)
	s, err := admission.Show(ctx, dir, id)
	if err != nil || s.State != "interrupted" || s.Active != 0 {
		t.Fatal("stale job reported live", s, err)
	}
}

func TestRejectInvalidConfigAndLinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config(dir)
	cfg.Publication = "../shared"
	if _, _, err := admission.Begin(t.Context(), cfg); failure.Primary(err) != failure.CodeInvalid {
		t.Error(err)
	}
	if _, err := admission.Show(t.Context(), dir, "../escaped"); failure.Primary(err) != failure.CodeInvalid {
		t.Error(err)
	}
	if err := os.Symlink(filepath.Join(dir, "unknown"), filepath.Join(dir, "publish-wireless.lock")); err != nil {
		t.Skip(err)
	}
	if _, _, err := admission.Begin(t.Context(), config(dir)); !errors.Is(err, disk.ErrUnsafe) {
		t.Error(err)
	}
}
