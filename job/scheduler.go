package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/event"
	"github.com/gatework/netops/v2/failure"
)

// Status is how a run ended.
type Status string

// Run statuses.
const (
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// Run is the record of one execution. Summary comes from the job and must
// not contain device output.
type Run struct {
	Job      string         `json:"job"`
	Started  time.Time      `json:"started"`
	Finished time.Time      `json:"finished"`
	Status   Status         `json:"status"`
	Codes    []failure.Code `json:"codes,omitempty"`
	Summary  string         `json:"summary,omitempty"`
}

// Duration returns how long the run took.
func (r Run) Duration() time.Duration { return r.Finished.Sub(r.Started) }

func (r Run) clone() Run {
	r.Codes = slices.Clone(r.Codes)
	return r
}

// History persists runs.
type History interface {
	Record(ctx context.Context, r Run) error
	Last(ctx context.Context, job string, n int) ([]Run, error)
}

// Job is one scheduled operation. Run returns a one-line summary.
type Job struct {
	Name    string
	Spec    Spec
	Timeout time.Duration // zero means no bound
	Run     func(ctx context.Context) (summary string, err error)
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// Options configure a Scheduler.
type Options struct {
	History History
	Events  event.Publisher
	Source  string // event source, the tool name
	Logger  *slog.Logger
	Now     func() time.Time
}

// Scheduler runs jobs on their specs.
type Scheduler struct {
	jobs []Job
	o    Options
}

// NewScheduler validates the jobs.
func NewScheduler(jobs []Job, o Options) (*Scheduler, error) {
	seen := map[string]bool{}
	for _, j := range jobs {
		if !namePattern.MatchString(j.Name) || seen[j.Name] || j.Run == nil || j.Timeout < 0 {
			return nil, fmt.Errorf("%w: job %q", ErrInvalid, j.Name)
		}
		if j.Spec.every == 0 && j.Spec.cron == nil {
			return nil, fmt.Errorf("%w: job %q has no schedule", ErrInvalid, j.Name)
		}
		seen[j.Name] = true
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Scheduler{jobs: slices.Clone(jobs), o: o}, nil
}

// Run blocks until ctx is cancelled, running every job on its schedule. It
// waits for runs in progress to observe the cancellation before returning.
func (s *Scheduler) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	for _, j := range s.jobs {
		wg.Go(func() { s.loop(ctx, j) })
	}
	wg.Wait()
	return ctx.Err()
}

// RunNow executes j once, records the run and publishes a failure event.
// It returns the record.
func (s *Scheduler) RunNow(ctx context.Context, j Job) Run {
	r := Run{Job: j.Name, Started: s.o.Now().UTC()}
	runCtx := ctx
	if j.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, j.Timeout)
		defer cancel()
	}
	err := invoke(func() error {
		var runErr error
		r.Summary, runErr = j.Run(runCtx)
		return runErr
	})
	r.Finished = s.o.Now().UTC()
	switch {
	case err == nil:
		r.Status = StatusSucceeded
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		r.Status, r.Codes = StatusCancelled, []failure.Code{failure.CodeCancelled}
	default:
		r.Status, r.Codes = StatusFailed, failure.Classify(err)
	}
	s.report(ctx, r, err)
	return r
}

// invoke contains panics at application callback boundaries. Never expose
// panic values or retry a job whose side effects are unknown.
func invoke(fn func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = failure.New(failure.CodeInternal, "job callback")
		}
	}()
	return fn()
}

func (s *Scheduler) report(ctx context.Context, r Run, err error) {
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	if s.o.History != nil {
		if herr := invoke(func() error { return s.o.History.Record(persist, r.clone()) }); herr != nil {
			s.o.Logger.WarnContext(ctx, "job history not recorded", slog.String("job", r.Job), slog.String("code", string(failure.Primary(herr))))
		}
	}
	if r.Status == StatusFailed {
		e, eerr := event.New(event.Event{
			Kind: event.KindJobFailed, Severity: assess.SeverityMedium, At: r.Finished, Source: s.o.Source,
			Subject: "job:" + r.Job, Summary: "scheduled job " + r.Job + " failed",
			Fields: event.Fields("code", string(failure.Primary(err))),
		})
		if eerr == nil {
			if perr := invoke(func() error { return event.Emit(persist, s.o.Events, e) }); perr != nil {
				s.o.Logger.WarnContext(ctx, "job failure event not delivered", slog.String("job", r.Job), slog.String("code", string(failure.Primary(perr))))
			}
		}
	}
	if observer, ok := ctx.Value(observerKey{}).(func(Run)); ok && observer != nil {
		if oerr := invoke(func() error { observer(r.clone()); return nil }); oerr != nil {
			s.o.Logger.WarnContext(ctx, "job observer failed", slog.String("job", r.Job), slog.String("code", string(failure.Primary(oerr))))
		}
	}
}

func (s *Scheduler) loop(ctx context.Context, j Job) {
	for ctx.Err() == nil {
		now := s.o.Now()
		next := j.Spec.Next(now)
		if next.IsZero() {
			return
		}
		timer := time.NewTimer(next.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if ctx.Err() == nil {
			s.RunNow(ctx, j)
		}
	}
}
