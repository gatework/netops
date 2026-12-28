package admission_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gatework/netops/v2/admission"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/device"
)

func TestJobStatusRetention(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config(dir)
	running, _ := start(t, cfg)
	s, _ := admission.Current(running)
	var oldest string
	for i := range 130 {
		fixture := s
		fixture.JobID = rand.Text()
		fixture.StartedAt = s.StartedAt.Add(time.Duration(i-150) * time.Minute)
		fixture.UpdatedAt = fixture.StartedAt
		fixture.State = "finished"
		raw, err := json.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, fixture.JobID)
		if err = os.WriteFile(path+".json", raw, 0600); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			oldest = path
			for _, suffix := range []string{".lock", ".cancel"} {
				if err = os.WriteFile(path+suffix, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	cfg.Publication = "another"
	_, finish := start(t, cfg)
	finish()
	entries, err := admission.List(t.Context(), dir)
	if err != nil || len(entries) != 129 {
		t.Fatalf("retention returned %d jobs: %v", len(entries), err)
	}
	if s, err := admission.Show(t.Context(), dir, s.JobID); err != nil || s.State != "running" {
		t.Error("pruned an active job", s, err)
	}
	for _, suffix := range []string{".json", ".lock", ".cancel"} {
		if _, err := os.Lstat(oldest + suffix); !errors.Is(err, os.ErrNotExist) {
			t.Error("orphaned", suffix, err)
		}
	}
}

func TestJobProgressCoalescesWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		ctx, finish := start(t, config(dir))
		defer finish()
		p := take(ctx, t)
		defer p.Release()
		p.Ready()
		s, _ := admission.Current(ctx)
		synctest.Wait()
		for range 10000 {
			p.CommandSent()()
		}
		check := func(n int) {
			fromDisk, err := admission.Show(ctx, dir, s.JobID)
			if err != nil || fromDisk.Commands != n {
				t.Fatalf("commands=%d want=%d err=%v", fromDisk.Commands, n, err)
			}
		}
		check(0)
		time.Sleep(201 * time.Millisecond)
		synctest.Wait()
		check(10000)
	})
}

func TestBatchTaskDeadlineAndCounters(t *testing.T) {
	t.Parallel()
	cfg := config(t.TempDir())
	cfg.DeviceTimeout = time.Second
	synctest.Test(t, func(t *testing.T) {
		ctx, finish := start(t, cfg)
		defer finish()
		devices := []device.Device{{ID: "a", Mgmt: netip.MustParseAddr("192.0.2.1")}}
		for _, timeout := range []time.Duration{50 * time.Millisecond, 2 * time.Second} {
			start := time.Now()
			rep, err := batch.Run(ctx, devices, batch.Options[int]{
				Timeout: timeout,
				Task: func(ctx context.Context, _ device.Device) (int, error) {
					done := batch.Persisting(ctx)
					defer done()
					s, _ := admission.Current(ctx)
					if s.Persisting != 1 {
						t.Error("no persistence counter")
					}
					<-ctx.Done()
					return 0, ctx.Err()
				},
			})
			if err != nil || !errors.Is(rep.Results[0].Err, context.DeadlineExceeded) || time.Since(start) != min(timeout, cfg.DeviceTimeout) {
				t.Error("unexpected deadline", time.Since(start), rep, err)
			}
		}
		s, _ := admission.Current(ctx)
		if s.Started != 2 || s.Completed != 2 || s.Failed != 2 || s.Persisting != 0 {
			t.Errorf("counter mismatch: %+v", s)
		}
	})
}
