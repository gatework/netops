package job_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gatework/netops/v2/event"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/job"
)

func TestSpec_Next(t *testing.T) {
	t.Parallel()
	shanghai, _ := time.LoadLocation("Asia/Shanghai")
	base := time.Date(2026, 11, 21, 10, 7, 30, 0, shanghai) // Saturday
	tests := []struct {
		expr string
		want string
	}{
		{"@every 5m", "2026-11-21 10:12:30"},
		{"@hourly", "2026-11-21 11:00:00"},
		{"@daily", "2026-11-22 00:00:00"},
		{"30 2 * * 1-5", "2026-11-23 02:30:00"},
		{"*/15 * * * *", "2026-11-21 10:15:00"},
		{"0 9 1 * *", "2026-12-01 09:00:00"},
		{"0 0 13 * 5", "2026-11-27 00:00:00"}, // Friday or the 13th, whichever first
		{"0 0 * * 0", "2026-11-22 00:00:00"},
		{"@weekly", "2026-11-22 00:00:00"},
		{"@midnight", "2026-11-22 00:00:00"},
		{"@monthly", "2026-12-01 00:00:00"},
		{"0 0 31 * *", "2026-12-31 00:00:00"},
		{"0 0 29 2 *", "2028-02-29 00:00:00"},
	}
	for _, tc := range tests {
		s, err := job.ParseSpec(tc.expr, shanghai)
		if err != nil {
			t.Fatal(tc.expr, err)
		}
		if got := s.Next(base).In(shanghai).Format(time.DateTime); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.expr, got, tc.want)
		}
	}
	for _, bad := range []string{"", "* * * *", "60 * * * *", "@every 10s", "5-1 * * * *", "*/0 * * * *", "0 0 31 2 *x"} {
		if _, err := job.ParseSpec(bad, nil); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("%q accepted", bad)
		}
	}
	never, _ := job.ParseSpec("0 0 31 2 *", nil)
	if !never.Next(base).IsZero() {
		t.Error("February 31 fired")
	}
}

func TestEvery(t *testing.T) {
	t.Parallel()
	base := time.Unix(0, 0)
	s, err := job.Every(30 * time.Second)
	if err != nil || !s.Next(base).Equal(base.Add(30*time.Second)) {
		t.Fatalf("30-second sampling schedule: %v, %v", s, err)
	}
	if _, err := job.Every(time.Millisecond); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("sub-second interval: %v", err)
	}
}

type memHistory struct {
	mu   sync.Mutex
	runs []job.Run
}

func (h *memHistory) Record(_ context.Context, r job.Run) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs = append(h.runs, r)
	return nil
}

func (h *memHistory) Last(context.Context, string, int) ([]job.Run, error) { return nil, nil }

func (h *memHistory) snapshot() []job.Run {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]job.Run(nil), h.runs...)
}

func TestScheduler(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		spec, _ := job.ParseSpec("@every 10m", nil)
		h := &memHistory{}
		var sink event.Memory
		bus, _ := event.NewBus(event.Route{Sink: &sink})
		n := 0
		s, err := job.NewScheduler([]job.Job{{
			Name: "backup", Spec: spec,
			Run: func(ctx context.Context) (string, error) {
				n++
				time.Sleep(15 * time.Minute) // longer than the interval: no overlap
				if n == 2 {
					return "", failure.New(failure.CodeTimeout, "backup")
				}
				return "ok", nil
			},
		}}, job.Options{History: h, Events: bus, Source: "test"})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		_ = s.Run(ctx)
		runs := h.snapshot()
		if len(runs) < 2 || runs[0].Status != job.StatusSucceeded || runs[1].Status != job.StatusFailed {
			t.Fatalf("runs %+v", runs)
		}
		for i := 1; i < len(runs); i++ {
			if runs[i].Started.Before(runs[i-1].Finished) {
				t.Error("runs overlap")
			}
		}
		if ev := sink.Events(); len(ev) != 1 || ev[0].Kind != event.KindJobFailed {
			t.Errorf("events %+v", ev)
		}
	})
}

func ExampleParseSpec() {
	s, _ := job.ParseSpec("30 2 * * 1-5", time.UTC)
	fmt.Println(s.Next(time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)).Format(time.DateTime))
	// Output: 2026-11-23 02:30:00
}

func TestNextDSTAndLargeStep(t *testing.T) {
	t.Parallel()
	if _, err := job.ParseSpec(fmt.Sprintf("1/%d * * * *", int(^uint(0)>>1)), nil); err == nil {
		t.Error("accepted unbounded step")
	}
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := job.ParseSpec("0 3 * * *", loc)
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 3, 8, 1, 0, 0, 0, loc)
	if got := spec.Next(after); !got.Equal(after.Add(time.Hour)) {
		t.Errorf("next %v", got)
	}
	spec, err = job.ParseSpec("0 1 * * *", loc)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	if got := spec.Next(first); !got.Equal(first.Add(time.Hour)) {
		t.Errorf("fall back: %v", got)
	}
}

func FuzzScheduleProgress(f *testing.F) {
	f.Add("0 3 * * *")
	f.Add("1/9223372036854775807 * * * *")
	f.Add("@every 10s")
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		f.Fatal(err)
	}
	start := time.Date(2026, 3, 8, 1, 0, 0, 0, loc)
	f.Fuzz(func(t *testing.T, s string) {
		spec, err := job.ParseSpec(s, loc)
		if err != nil {
			return
		}
		if next := spec.Next(start); !next.IsZero() && !next.After(start) {
			t.Fatal("schedule did not advance")
		}
	})
}

func TestRejectCronExtensions(t *testing.T) {
	t.Parallel()
	for _, expr := range []string{
		"0 0 * * 7", "0 0 * * 1-7", "0 0 * * 0,7", "0 0 * * 07",
		"CRON_TZ=UTC 0 0 * * *", "TZ=UTC 0 * * *", "0 0 * * MON", "0 0 * DEC *", "0 0 ? * *",
		"* * * * * *", "@yearly", "0,,5 * * * *", "0, * * * *", "*/61 * * * *", "* * * * */8",
	} {
		if _, err := job.ParseSpec(expr, nil); !errors.Is(err, job.ErrInvalid) {
			t.Errorf("accepted %q", expr)
		}
	}
	if _, err := job.ParseSpec("0 0 * * 7", nil); !strings.Contains(err.Error(), "0 for Sunday") {
		t.Errorf("missing migration guidance: %v", err)
	}
}

type brokenHistory struct{ memHistory }

func (*brokenHistory) Record(_ context.Context, r job.Run) error {
	r.Codes[0] = failure.CodeTimeout
	panic("private-history")
}

type brokenPublisher struct{}

func (brokenPublisher) Publish(context.Context, ...event.Event) error {
	panic("private-publisher")
}

func TestSchedulerCallbackIsolation(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	s, err := job.NewScheduler(nil, job.Options{
		Source: "test", Logger: slog.New(slog.NewJSONHandler(&log, nil)), History: &brokenHistory{}, Events: brokenPublisher{},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := job.Observe(t.Context(), func(r job.Run) {
		r.Codes[0] = failure.CodeTimeout
		panic("private-observer")
	})
	r := s.RunNow(ctx, job.Job{Name: "backup", Run: func(context.Context) (string, error) { panic("private-run") }})
	if r.Status != job.StatusFailed || len(r.Codes) != 1 || r.Codes[0] != failure.CodeInternal || r.Summary != "" {
		t.Fatalf("panic result: %+v", r)
	}
	if strings.Contains(log.String(), "private-") || strings.Count(log.String(), "internal") != 3 {
		t.Fatalf("unsafe or missing callback diagnostics: %s", log.String())
	}
}

func TestSchedulerContinuesAfterPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		spec, _ := job.Every(time.Second)
		h := &memHistory{}
		n := 0
		s, err := job.NewScheduler([]job.Job{{
			Name: "sample", Spec: spec, Run: func(context.Context) (string, error) {
				n++
				if n == 1 {
					panic("private-run")
				}
				cancel()
				return "ok", nil
			},
		}}, job.Options{History: h, Source: "test", Now: func() time.Time { return time.Now().Add(24 * time.Hour) }})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		err = s.Run(ctx)
		runs := h.snapshot()
		if !errors.Is(err, context.Canceled) || time.Since(start) != 2*time.Second || len(runs) != 2 || runs[0].Status != job.StatusFailed || runs[1].Status != job.StatusSucceeded {
			t.Fatalf("after panic: %+v %v", runs, err)
		}
	})
}
