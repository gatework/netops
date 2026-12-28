// Package admission coordinates live device sessions and publication ownership
// between commands using the same local environment directory.
package admission

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/disk"
)

// Config describes a resolved command. Dir must be the same private runtime
// directory for every process in an environment. Publication, if nonempty,
// identifies the exclusive publication domain within Dir.
type Config struct {
	Dir, Module, Publication              string
	MaxParallel, ModuleParallel, Parallel int
	DeviceTimeout                         time.Duration
}

// Snapshot contains counters only. It deliberately carries no device names,
// addresses, command text, responses, error details or credentials.
type Snapshot struct {
	JobID          string    `json:"job_id"`
	Module         string    `json:"module"`
	Publication    string    `json:"publication,omitempty"`
	State          string    `json:"state"`
	StartedAt      time.Time `json:"started_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	MaxParallel    int       `json:"max_parallel"`
	ModuleParallel int       `json:"module_parallel"`
	Parallel       int       `json:"parallel"`
	Waiting        int       `json:"waiting"`
	Active         int       `json:"active"`
	Peak           int       `json:"peak"`
	Online         int       `json:"online"`
	Commands       int       `json:"commands"`
	InFlight       int       `json:"in_flight"`
	PeakInFlight   int       `json:"peak_in_flight"`
	Planned        int       `json:"planned"`
	Started        int       `json:"started"`
	Persisting     int       `json:"persisting"`
	Completed      int       `json:"completed"`
	Failed         int       `json:"failed"`
	Skipped        int       `json:"skipped"`
}

type key struct{}
type job struct {
	bind                func(context.Context) (context.Context, context.CancelFunc)
	lifetimeErr         func() error
	timeout             time.Duration
	dir                 string
	mu                  sync.Mutex
	status              Snapshot
	slots               chan struct{}
	scan                chan struct{}
	wake                chan struct{}
	nextModule, nextEnv int
}

var (
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.:-]{0,95}$`)
	idPattern   = regexp.MustCompile(`^[A-Z2-7]{26,64}$`)
)

// Begin reserves the publication domain before any workers can start. Call
// finish after all sessions have closed, even on failure or cancellation.
// A finished job records completion of scheduling, not successful collection.
func Begin(ctx context.Context, cfg Config) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if ctx.Value(key{}) != nil || cfg.DeviceTimeout < 0 || cfg.Dir == "" ||
		!namePattern.MatchString(cfg.Module) || cfg.Publication != "" && !namePattern.MatchString(cfg.Publication) ||
		cfg.MaxParallel <= 0 || cfg.MaxParallel > batch.MaxWorkers || cfg.ModuleParallel <= 0 || cfg.ModuleParallel > batch.MaxWorkers ||
		cfg.Parallel <= 0 || cfg.Parallel > batch.MaxWorkers {
		return nil, nil, failure.New(failure.CodeInvalid, "admission")
	}
	if err := disk.PrepareDir(cfg.Dir); err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	s := Snapshot{
		JobID: rand.Text(), Module: cfg.Module, Publication: cfg.Publication,
		State: "running", StartedAt: now, UpdatedAt: now,
		MaxParallel: cfg.MaxParallel, ModuleParallel: min(cfg.MaxParallel, cfg.ModuleParallel),
		Parallel: min(cfg.MaxParallel, cfg.Parallel),
	}
	var publication io.Closer
	if cfg.Publication != "" {
		lock, err := disk.TryLock(filepath.Join(cfg.Dir, "publish-"+cfg.Publication+".lock"))
		if err != nil {
			return nil, nil, err
		}
		if lock == nil {
			return nil, nil, failure.New(failure.CodeBusy, "admission").Because("publication_conflict")
		}
		publication = lock
	}
	owner, err := register(ctx, cfg.Dir, s)
	if err != nil {
		if publication != nil {
			_ = publication.Close()
		}
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	j := &job{
		bind: bindLifetime(ctx), lifetimeErr: ctx.Err,
		timeout: cfg.DeviceTimeout, dir: cfg.Dir, status: s,
		slots: make(chan struct{}, s.Parallel), scan: make(chan struct{}, 1), wake: make(chan struct{}, 1),
	}
	ctx = context.WithValue(ctx, key{}, j)
	ctx = batch.WithMonitor(ctx, j)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); j.watch(ctx, cancel, stop, s) }()
	finish := sync.OnceFunc(func() {
		close(stop)
		<-done
		cancel()
		_ = owner.Close()
		if publication != nil {
			_ = publication.Close()
		}
		prune(context.WithoutCancel(ctx), cfg.Dir)
	})
	return ctx, finish, nil
}

func save(ctx context.Context, dir string, s Snapshot) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = disk.WriteFile(ctx, filepath.Join(dir, s.JobID+".json"), data)
	return err
}

func currentJob(ctx context.Context) *job {
	j, _ := ctx.Value(key{}).(*job)
	return j
}

// Current returns an in-process snapshot without waiting for a disk update.
func Current(ctx context.Context) (Snapshot, bool) {
	j := currentJob(ctx)
	if j == nil {
		return Snapshot{}, false
	}
	return j.snapshot(), true
}

func (j *job) snapshot() Snapshot {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status
}

func (j *job) update(fn func(*Snapshot)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	fn(&j.status)
	j.status.UpdatedAt = time.Now().UTC()
}

// watch coalesces status writes. The owner lock, not the clock or PID, is
// authoritative for a crashed process. Never detach a *device* context here.
func (j *job) watch(ctx context.Context, cancel context.CancelFunc, stop <-chan struct{}, previous Snapshot) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	path := filepath.Join(j.dir, previous.JobID+".cancel")
	for {
		select {
		case <-stop:
			j.update(func(s *Snapshot) {
				s.State = "finished"
				if ctx.Err() != nil {
					s.State = "cancelled"
				}
			})
			cancel()
			_ = save(context.WithoutCancel(ctx), j.dir, j.snapshot())
			_ = os.Remove(path)
			return
		case <-ticker.C:
			if _, err := os.Lstat(path); err == nil {
				cancel()
			}
			s := j.snapshot()
			if s != previous && save(context.WithoutCancel(ctx), j.dir, s) == nil {
				previous = s
			}
		}
	}
}

// List returns the newest jobs first. An unused directory needs no setup.
func List(ctx context.Context, dir string) ([]Snapshot, error) {
	out := []Snapshot{}
	if err := disk.CheckPrivate(dir); errors.Is(err, os.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !idPattern.MatchString(id) {
			continue
		}
		s, err := Show(ctx, dir, id)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Snapshot) int { return b.StartedAt.Compare(a.StartedAt) })
	return out, ctx.Err()
}

// Show inspects one job. A dead owner never reports live sessions.
func Show(ctx context.Context, dir, id string) (Snapshot, error) {
	if !idPattern.MatchString(id) {
		return Snapshot{}, failure.New(failure.CodeInvalid, "job id")
	}
	if err := disk.CheckPrivate(dir); err != nil {
		return Snapshot{}, err
	}
	s, err := load(ctx, dir, id)
	if err != nil || s.State != "running" {
		return s, err
	}
	owner, err := disk.TryReadLock(filepath.Join(dir, id+".lock"))
	// A concurrent prune or a missing owner file must not create a new lock.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Snapshot{}, err
	}
	if err == nil && owner == nil {
		return s, nil
	}
	if owner != nil {
		defer owner.Close()
	}
	// The owner can complete between the first read and the lock probe.
	s, err = load(ctx, dir, id)
	if err == nil && s.State == "running" {
		s.State = "interrupted"
		s.Active, s.Waiting, s.Online, s.Persisting, s.InFlight = 0, 0, 0, 0, 0
	}
	return s, err
}

func load(ctx context.Context, dir, id string) (Snapshot, error) {
	path := filepath.Join(dir, id+".json")
	info, err := os.Lstat(path)
	if err != nil {
		return Snapshot{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return Snapshot{}, disk.ErrUnsafe
	}
	body, _, err := disk.ReadFile(ctx, path, 4096)
	if err != nil {
		return Snapshot{}, err
	}
	var s Snapshot
	if json.Unmarshal(body, &s) != nil || s.JobID != id || !namePattern.MatchString(s.Module) ||
		s.Publication != "" && !namePattern.MatchString(s.Publication) || s.StartedAt.IsZero() || s.UpdatedAt.IsZero() ||
		(s.State != "running" && s.State != "finished" && s.State != "cancelled") {
		return Snapshot{}, failure.New(failure.CodeInvalid, "job status")
	}
	return s, nil
}

// Cancel requests cooperative cancellation. It never sends an OS signal.
func Cancel(ctx context.Context, dir, id string) error {
	s, err := Show(ctx, dir, id)
	if err != nil {
		return err
	}
	if s.State != "running" {
		return failure.New(failure.CodeInvalid, "job").Because("not_running")
	}
	path := filepath.Join(dir, id+".cancel")
	if _, err = disk.WriteFile(ctx, path, nil); err != nil {
		return err
	}
	// The owner may have left before the request was committed.
	if after, err := Show(context.WithoutCancel(ctx), dir, id); errors.Is(err, os.ErrNotExist) || err == nil && after.State != "running" {
		_ = os.Remove(path)
	}
	return nil
}
