package ops_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/health"
	"github.com/gatework/netops/v2/internal/fake"
	"github.com/gatework/netops/v2/lease"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/rollout"
)

type leaseStore struct {
	mu       sync.Mutex
	live     map[string]lease.Lease
	renew    func(context.Context) error
	delay    time.Duration
	releases int
}

func (s *leaseStore) Get(_ context.Context, id string) (lease.Lease, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.live[id]
	return cur, ok, nil
}

func (s *leaseStore) Update(ctx context.Context, id string, fn func(lease.Lease, bool) (lease.Lease, bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	cur, ok := s.live[id]
	next, keep, err := fn(cur, ok)
	if err != nil {
		return err
	}
	if !keep {
		delete(s.live, id)
		s.releases++
		return nil
	}
	if !ok && s.delay > 0 {
		time.Sleep(s.delay)
	}
	if ok && next.Token == cur.Token && s.renew != nil {
		if err := s.renew(ctx); err != nil {
			return err
		}
	}
	s.live[id] = next
	return nil
}

func TestDeployLeaseExcludesRepeatedPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{"same actor", 0},
		{"several terms later", 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dial, devs := lab(1, "hostname sw")
				st := &leaseStore{live: make(map[string]lease.Lease)}
				req := ops.DeployRequest[fake.Config]{
					Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs),
					Dialer: dial, Read: fake.Read, Journal: new(journals).For,
					Leases: lease.NewManager(st, nil), LeaseTTL: 3 * time.Second, Holder: lease.Holder{Tool: "test", Actor: "alice", Purpose: "same"},
				}
				devs["sw1"].AfterWrite = func(*fake.Device) {
					time.Sleep(tc.delay)
					again, err := deployForTest(t.Context(), req)
					if err != nil || !again.Stopped || len(again.Waves) != 1 || again.Waves[0].Outcomes[0].Record.Failure != failure.CodeBusy {
						t.Errorf("overlapping deployment: %+v, %v", again, err)
					}
				}
				rep, err := deployForTest(t.Context(), req)
				if err != nil || !rep.Succeeded() || dial.Opens() != 1 || st.releases != 1 || len(st.live) != 0 {
					t.Fatalf("deployment err=%v, opens=%d, releases=%d, active=%d", err, dial.Opens(), st.releases, len(st.live))
				}
			})
		})
	}
}

func TestDeployLeaseLossStopsWaveAndCorrectsReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		block bool
	}{
		{"renewal failed", false},
		{"renewal blocked until expiry", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dial, devs := lab(2, "hostname sw")
				j := &journals{}
				st := &leaseStore{live: make(map[string]lease.Lease)}
				st.renew = func(ctx context.Context) error {
					if tc.block {
						<-ctx.Done()
						return ctx.Err()
					}
					return errors.New("lease store offline")
				}
				req := ops.DeployRequest[fake.Config]{
					Mode: apply.ModeExecute, Plans: plans(t, 2, "ntp 1", devs),
					Dialer: dial, Read: fake.Read, Journal: j.For, Save: true,
					Leases: lease.NewManager(st, nil), LeaseTTL: 3 * time.Second, Holder: lease.Holder{Tool: "test"},
					Strategy: rollout.Strategy{WaveSize: 1, MaxFailures: 2},
					Health: func(ctx context.Context, _ ops.Session, d device.Device) (health.Snapshot, error) {
						if len(devs[d.ID].Writes()) > 0 {
							select {
							case <-ctx.Done():
								return health.Snapshot{}, ctx.Err()
							case <-time.After(5 * time.Second):
								t.Error("health check outlived lease")
							}
						}
						return health.Snapshot{}, nil
					},
				}
				start := time.Now()
				rep, err := deployForTest(t.Context(), req)
				if failure.Primary(err) != failure.CodeUnconfirmed || !rep.Stopped || rep.Succeeded() || len(rep.Pending) != 1 || time.Since(start) > req.LeaseTTL {
					t.Fatalf("lease loss after %v: stopped=%v pending=%d err=%v", time.Since(start), rep.Stopped, len(rep.Pending), err)
				}
				o := rep.Waves[0].Outcomes[0]
				if o.Record.Status != apply.StatusUncertain || o.Saved || o.Succeeded() || j.last("chg/sw1").Status != apply.StatusUncertain {
					t.Fatalf("unsettled write: %+v", o)
				}
				if len(st.live) != 0 || st.releases != 1 || dial.Opens() != 1 || len(devs["sw1"].Writes()) != 1 {
					t.Fatal("lease leaked or execution repeated")
				}
			})
		})
	}
}

func TestDeployLeaseExpiredDuringAcquisition(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dial, devs := lab(1, "hostname sw")
		st := &leaseStore{live: make(map[string]lease.Lease), delay: 2 * time.Second}
		rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
			Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs),
			Dialer: dial, Read: fake.Read, Journal: new(journals).For,
			Leases: lease.NewManager(st, nil), LeaseTTL: time.Second, Holder: lease.Holder{Tool: "test"},
		})
		if failure.Primary(err) != failure.CodeUnconfirmed || !rep.Stopped || len(rep.Pending) != 1 || dial.Opens() != 0 || st.releases != 1 {
			t.Fatalf("expired lease admitted work: %+v, %v, opens=%d, releases=%d", rep, err, dial.Opens(), st.releases)
		}
	})
}

func TestDeployCancellationJoinsRenewerBeforeRelease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		dial, devs := lab(1, "hostname sw")
		st := &leaseStore{live: make(map[string]lease.Lease)}
		var joined bool
		st.renew = func(ctx context.Context) error {
			cancel()
			<-ctx.Done()
			joined = true
			return ctx.Err()
		}
		rep, err := deployForTest(ctx, ops.DeployRequest[fake.Config]{
			Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs),
			Dialer: dial, Read: fake.Read, Journal: new(journals).For,
			Leases: lease.NewManager(st, nil), LeaseTTL: 3 * time.Second, Holder: lease.Holder{Tool: "test"},
			Health: func(ctx context.Context, _ ops.Session, _ device.Device) (health.Snapshot, error) {
				<-ctx.Done()
				return health.Snapshot{}, ctx.Err()
			},
		})
		if !errors.Is(err, context.Canceled) || !rep.Interrupted || !joined || st.releases != 1 || len(devs["sw1"].Writes()) != 0 {
			t.Fatalf("cancel: %v, interrupted=%v, joined=%v, releases=%d", err, rep.Interrupted, joined, st.releases)
		}
	})
}

type correctionJournal struct {
	apply.Journal
	err error
}

func (j correctionJournal) Write(ctx context.Context, rec apply.Record) error {
	if rec.Status == apply.StatusUncertain {
		if _, bounded := ctx.Deadline(); !bounded || ctx.Err() != nil {
			return errors.New("invalid correction deadline")
		}
		return j.err
	}
	return j.Journal.Write(ctx, rec)
}

func TestDeployLeaseLossRetainsCorrectionError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dial, devs := lab(1, "hostname sw")
		st := &leaseStore{live: make(map[string]lease.Lease)}
		renewErr, writeErr := errors.New("renew failed"), errors.New("journal failed")
		st.renew = func(context.Context) error { return renewErr }
		j := new(journals)
		rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
			Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs), Save: true,
			Dialer: dial, Read: fake.Read, Journal: func(p *change.Plan[fake.Config]) apply.Journal {
				return correctionJournal{j.For(p), writeErr}
			},
			Leases: lease.NewManager(st, nil), LeaseTTL: 3 * time.Second, Holder: lease.Holder{Tool: "test"},
			Health: func(ctx context.Context, _ ops.Session, d device.Device) (health.Snapshot, error) {
				if len(devs[d.ID].Writes()) > 0 {
					<-ctx.Done()
				}
				return health.Snapshot{}, nil
			},
		})
		if !errors.Is(err, renewErr) || !errors.Is(err, writeErr) || !rep.Stopped || rep.Succeeded() {
			t.Fatalf("lost errors: %v, stopped=%v", err, rep.Stopped)
		}
		o := rep.Waves[0].Outcomes[0]
		if !o.Record.Unconfirmed || o.Record.Status != apply.StatusUncertain || !slices.Contains(o.Codes, failure.CodeStorage) ||
			o.Saved || len(devs["sw1"].Writes()) != 1 || j.last("chg/sw1").Status != apply.StatusExecuting {
			t.Fatalf("unconfirmed outcome: %+v", o)
		}
	})
}

type cleanupFailure struct {
	*leaseStore
	fail error
}

func (s cleanupFailure) Update(ctx context.Context, id string, fn func(lease.Lease, bool) (lease.Lease, bool, error)) error {
	return s.leaseStore.Update(ctx, id, func(cur lease.Lease, present bool) (lease.Lease, bool, error) {
		next, keep, err := fn(cur, present)
		if !keep && err == nil {
			if _, ok := ctx.Deadline(); !ok {
				return cur, true, errors.New("missing cleanup deadline")
			}
			return cur, true, s.fail
		}
		return next, keep, err
	})
}

func TestDeployPartialLeaseFailureStopsDespiteBudget(t *testing.T) {
	t.Parallel()
	dial, devs := lab(3, "hostname sw")
	ctx := t.Context()
	ds := devices(3)
	st := cleanupFailure{&leaseStore{live: map[string]lease.Lease{}}, errors.New("cleanup failed")}
	manager := lease.NewManager(st, nil)
	if _, err := manager.Acquire(ctx, []string{lease.Key(ds[1])}, lease.Holder{Tool: "other"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	rep, err := deployForTest(ctx, ops.DeployRequest[fake.Config]{Mode: apply.ModeExecute, Plans: plans(t, 3, "ntp 1", devs),
		Dialer: dial, Read: fake.Read, Journal: new(journals).For, Leases: manager, Holder: lease.Holder{Tool: "test", Purpose: "same"},
		Strategy: rollout.Strategy{WaveSize: 2, MaxFailures: 3}})
	if !errors.Is(err, lease.ErrHeld) || !errors.Is(err, lease.ErrCleanup) || !errors.Is(err, st.fail) || failure.Primary(err) != failure.CodeStorage ||
		dial.Opens() != 0 || !rep.Stopped || len(rep.Pending) != 1 || len(rep.Waves[0].Outcomes) != 2 {
		t.Fatal(rep, err)
	}
}

func TestDeployLeaseCorrectionUsesOriginalJournal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dial, devs := lab(1, "hostname sw")
		st := &leaseStore{live: make(map[string]lease.Lease)}
		st.renew = func(context.Context) error { return errors.New("lost lease") }
		var attempts []*journals
		rep, err := deployForTest(t.Context(), ops.DeployRequest[fake.Config]{
			Mode: apply.ModeExecute, Plans: plans(t, 1, "ntp 1", devs),
			Dialer: dial, Read: fake.Read, Journal: func(p *change.Plan[fake.Config]) apply.Journal {
				j := new(journals)
				attempts = append(attempts, j)
				return j.For(p)
			},
			Leases: lease.NewManager(st, nil), LeaseTTL: 3 * time.Second, Holder: lease.Holder{Tool: "test"},
			Events: batch.Events[ops.Outcome]{Finished: func(batch.Result[ops.Outcome]) { time.Sleep(2 * time.Second) }},
		})
		if !rep.Stopped || failure.Primary(err) != failure.CodeUnconfirmed || len(attempts) != 1 || attempts[0].last("chg/sw1").Status != apply.StatusUncertain {
			t.Fatalf("lease correction split across %d journals, initial status=%v err=%v", len(attempts), attempts[0].last("chg/sw1").Status, err)
		}
	})
}
