package lease_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/netops/v2/lease"
	filelease "github.com/gatework/netops/v2/store/lease"
)

type interruptAcquire struct {
	lease.Store
	cancel context.CancelFunc
}

func (s interruptAcquire) Update(ctx context.Context, id string, update func(lease.Lease, bool) (lease.Lease, bool, error)) error {
	if id == "sw2" {
		s.cancel()
		return ctx.Err()
	}
	return s.Store.Update(ctx, id, func(cur lease.Lease, present bool) (lease.Lease, bool, error) {
		next, keep, err := update(cur, present)
		if _, bounded := ctx.Deadline(); present && !keep && !bounded {
			return cur, true, errors.New("unbounded lease cleanup")
		}
		return next, keep, err
	})
}

func TestAcquireCanceledPartwayReleasesLeaseWithinDeadline(t *testing.T) {
	t.Parallel()
	st, err := filelease.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := lease.NewManager(interruptAcquire{st, cancel}, nil)
	set, err := m.Acquire(ctx, []string{"sw1", "sw2"}, lease.Holder{Tool: "test"}, time.Minute)
	if !errors.Is(err, context.Canceled) || len(set.Leases) != 0 {
		t.Fatalf("partial acquisition returned %v, %v", set, err)
	}
	if _, ok, readErr := st.Get(t.Context(), "sw1"); ok || readErr != nil {
		t.Fatalf("unfinished cleanup after %v: present=%v, read=%v", err, ok, readErr)
	}
}

func TestAcquireFailurePreservesExistingLease(t *testing.T) {
	t.Parallel()
	st, err := filelease.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	m := lease.NewManager(st, func() time.Time { return now })
	h := lease.Holder{Tool: "test"}
	first, err := m.Acquire(t.Context(), []string{"sw1"}, h, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Acquire(t.Context(), []string{"sw3"}, lease.Holder{Tool: "other"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	for _, tc := range []struct {
		id   string
		want error
	}{
		{"\u3000", lease.ErrInvalid}, // a blank ID that sorts after sw1
		{"sw3", lease.ErrHeld},
	} {
		set, err := m.Acquire(t.Context(), []string{"sw1", "sw2", tc.id}, h, time.Minute)
		if !errors.Is(err, tc.want) || len(set.Leases) != 0 {
			t.Errorf("after %v: returned %d receipts, %v", tc.want, len(set.Leases), err)
		}
		cur, ok, err := st.Get(t.Context(), "sw1")
		if !ok || err != nil || cur.Token != first.Leases[0].Token {
			t.Errorf("after %v: original lease lost, present=%v err=%v", tc.want, ok, err)
		}
		if errors.Is(tc.want, lease.ErrInvalid) && !cur.Expires.Equal(first.Leases[0].Expires) {
			t.Error("invalid request renewed a lease before validation")
		}
		if _, ok, err := st.Get(t.Context(), "sw2"); ok || err != nil {
			t.Errorf("after %v: leaked new lease, present=%v err=%v", tc.want, ok, err)
		}
	}
}

type rejectSecondRenewal struct {
	lease.Store
	err error
}

func (s rejectSecondRenewal) Update(ctx context.Context, id string, update func(lease.Lease, bool) (lease.Lease, bool, error)) error {
	return s.Store.Update(ctx, id, func(cur lease.Lease, present bool) (lease.Lease, bool, error) {
		next, keep, err := update(cur, present)
		if err == nil && present && keep && id == "sw2" {
			return cur, true, s.err
		}
		return next, keep, err
	})
}

func TestRenewSharesOnlyConfirmedExpirations(t *testing.T) {
	t.Parallel()
	st, err := filelease.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	storeErr := errors.New("store write failed")
	m := lease.NewManager(rejectSecondRenewal{st, storeErr}, func() time.Time { return now })
	set, err := m.Acquire(t.Context(), []string{"sw1", "sw2"}, lease.Holder{Tool: "test"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(20 * time.Second)
	if err := m.Renew(t.Context(), &set, time.Minute); !errors.Is(err, storeErr) {
		t.Fatalf("lost write error: %v", err)
	}
	for _, receipt := range set.Leases {
		cur, ok, err := st.Get(t.Context(), receipt.Device)
		if err != nil || !ok || !cur.Expires.Equal(receipt.Expires) {
			t.Errorf("%s: confirmed until %v, receipt until %v, err=%v", receipt.Device, cur.Expires, receipt.Expires, err)
		}
	}
}

func TestRenewCannotReviveExpiredLease(t *testing.T) {
	t.Parallel()
	st, err := filelease.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	m := lease.NewManager(st, func() time.Time { return now })
	set, err := m.Acquire(t.Context(), []string{"sw1"}, lease.Holder{Tool: "first"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Renew(t.Context(), nil, time.Minute); !errors.Is(err, lease.ErrInvalid) {
		t.Errorf("accepted a missing lease set: %v", err)
	}
	if err := m.Renew(t.Context(), &set, 0); !errors.Is(err, lease.ErrInvalid) {
		t.Errorf("renewed for zero duration: %v", err)
	}
	now = now.Add(time.Minute)
	if err := m.Renew(t.Context(), &set, time.Minute); err == nil {
		t.Error("revived expired ownership")
	}
	if _, err := m.Acquire(t.Context(), []string{"sw1"}, lease.Holder{Tool: "next"}, time.Minute); err != nil {
		t.Errorf("expired token excluded another holder: %v", err)
	}
	if err := m.Renew(t.Context(), &set, time.Minute); !errors.Is(err, lease.ErrHeld) {
		t.Errorf("lost new holder information: %v", err)
	}
}

func TestManager_fileStore(t *testing.T) {
	t.Parallel()
	st, err := filelease.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(now.UnixNano())
	m := lease.NewManager(st, func() time.Time { return time.Unix(0, clock.Load()) })
	fabric := lease.Holder{Tool: "fabric", Actor: "alice", Purpose: "chg-1"}
	wlan := lease.Holder{Tool: "wireless", Actor: "bob", Purpose: "kick"}
	ctx := t.Context()

	set, err := m.Acquire(ctx, []string{"sw2", "sw1", "sw1"}, fabric, 10*time.Minute)
	if err != nil || len(set.Leases) != 2 {
		t.Fatalf("acquire %v %v", set, err)
	}
	_, err = m.Acquire(ctx, []string{"sw0", "sw1"}, wlan, time.Minute)
	var held *lease.HeldError
	if !errors.As(err, &held) || held.Lease.Holder != fabric {
		t.Fatalf("conflict %v", err)
	}
	if hs, _ := m.Holders(ctx, []string{"sw0", "sw1"}); len(hs) != 1 {
		t.Errorf("partial acquire not rolled back: %+v", hs)
	}
	again, err := m.Acquire(ctx, []string{"sw1"}, fabric, 10*time.Minute)
	if err != nil || again.Leases[0].Token != set.Leases[0].Token {
		t.Errorf("re-entry by the same holder: %v", err)
	}
	clock.Store(now.Add(11 * time.Minute).UnixNano())
	took, err := m.Acquire(ctx, []string{"sw1"}, wlan, time.Minute)
	if err != nil {
		t.Fatalf("expired lease not taken over: %v", err)
	}
	if err := m.Release(ctx, set); err != nil {
		t.Fatal(err)
	}
	if hs, _ := m.Holders(ctx, []string{"sw1", "sw2"}); len(hs) != 1 || hs[0].Holder != wlan {
		t.Errorf("release removed another holder's lease: %+v", hs)
	}
	_ = took
}

func TestManager_concurrent(t *testing.T) {
	t.Parallel()
	st, _ := filelease.Open(t.TempDir())
	m := lease.NewManager(st, nil)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			h := lease.Holder{Tool: fmt.Sprint("tool", i)}
			if _, err := m.Acquire(t.Context(), []string{"core1"}, h, time.Minute); err == nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Errorf("%d holders acquired one device", wins.Load())
	}
}
