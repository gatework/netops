package lease

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gatework/netops/v2/device"
)

// ErrHeld reports a device leased by another holder; it wraps *HeldError.
var ErrHeld = errors.New("lease: device is held")

// ErrCleanup reports a partial acquisition that could not be fully released.
var ErrCleanup = errors.New("lease: acquisition cleanup failed")

// ErrInvalid reports an invalid request.
var ErrInvalid = errors.New("lease: invalid")

// Key returns the lease key of a device: its management address, the one
// name every tool agrees on.
func Key(d device.Device) string { return d.Mgmt.Unmap().String() }

// Holder identifies who holds a lease. Two holders are the same only when
// every field is equal.
type Holder struct {
	Tool    string `json:"tool"`
	Actor   string `json:"actor,omitempty"`
	Purpose string `json:"purpose,omitempty"` // such as a plan ID
}

// String returns "tool/actor (purpose)".
func (h Holder) String() string {
	s := h.Tool
	if h.Actor != "" {
		s += "/" + h.Actor
	}
	if h.Purpose != "" {
		s += " (" + h.Purpose + ")"
	}
	return s
}

// Lease is one device's lease.
type Lease struct {
	Device   string    `json:"device"`
	Holder   Holder    `json:"holder"`
	Acquired time.Time `json:"acquired"`
	Expires  time.Time `json:"expires"`
	Token    string    `json:"token"`
}

// Expired reports whether the lease has lapsed at now.
func (l Lease) Expired(now time.Time) bool { return !now.Before(l.Expires) }

// HeldError names the current holder.
type HeldError struct {
	Lease Lease
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("lease: %s is held by %s until %s", e.Lease.Device, e.Lease.Holder, e.Lease.Expires.Format(time.RFC3339))
}

// Unwrap makes errors.Is(err, ErrHeld) true.
func (e *HeldError) Unwrap() error { return ErrHeld }

// Store keeps leases. Update runs fn on the current lease of device
// (present reports whether one exists) atomically with respect to every
// other Update of the same device, across processes. fn returns the lease
// to store, or keep=false to delete it.
type Store interface {
	Get(ctx context.Context, device string) (l Lease, present bool, err error)
	Update(ctx context.Context, device string, fn func(cur Lease, present bool) (next Lease, keep bool, err error)) error
}

// Manager acquires and releases leases.
type Manager struct {
	store Store
	now   func() time.Time
}

// NewManager returns a manager over store; now may be nil.
func NewManager(store Store, now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	return &Manager{store: store, now: now}
}

// Set is the leases one Acquire obtained.
type Set struct {
	Leases []Lease
}

const rollbackTimeout = 10 * time.Second

// Devices returns the leased device IDs.
func (s Set) Devices() []string {
	out := make([]string, len(s.Leases))
	for i, l := range s.Leases {
		out[i] = l.Device
	}
	return out
}

// Acquire leases every device for holder in sorted order. It renews leases
// held by the same holder and takes over expired leases. On failure it
// releases only newly acquired leases within a shared cleanup deadline.
// A conflict is reported with *HeldError.
func (m *Manager) Acquire(ctx context.Context, devices []string, h Holder, ttl time.Duration) (Set, error) {
	if h.Tool == "" || ttl <= 0 {
		return Set{}, fmt.Errorf("%w: holder tool and positive ttl required", ErrInvalid)
	}
	if slices.ContainsFunc(devices, func(id string) bool { return strings.TrimSpace(id) == "" }) {
		return Set{}, fmt.Errorf("%w: empty device", ErrInvalid)
	}
	ids := slices.Clone(devices)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	var set Set
	set.Leases = slices.Grow(set.Leases, len(ids))
	renewed := make(map[string]bool)
	for _, id := range ids {
		var got Lease
		err := m.store.Update(ctx, id, func(cur Lease, present bool) (Lease, bool, error) {
			now := m.now().UTC()
			if present && !cur.Expired(now) && cur.Holder != h {
				return cur, true, &HeldError{Lease: cur}
			}
			got = Lease{Device: id, Holder: h, Acquired: now, Expires: now.Add(ttl)}
			if present && cur.Holder == h && !cur.Expired(now) {
				got.Acquired, got.Token = cur.Acquired, cur.Token
				if got.Expires.Before(cur.Expires) {
					got.Expires = cur.Expires
				}
				renewed[id] = true
			} else {
				got.Token = rand.Text()
			}
			return got, true, nil
		})
		if err != nil {
			set.Leases = slices.DeleteFunc(set.Leases, func(l Lease) bool { return renewed[l.Device] })
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
			releaseErr := m.Release(cleanup, set)
			cancel()
			if releaseErr != nil {
				return Set{}, errors.Join(err, ErrCleanup, releaseErr)
			}
			return Set{}, err
		}
		set.Leases = append(set.Leases, got)
	}
	return set, nil
}

// Renew extends live leases by a positive ttl from now. An expired lease
// must be acquired again. A new holder is reported with *HeldError.
// Receipts advance only for updates confirmed by the store.
func (m *Manager) Renew(ctx context.Context, set *Set, ttl time.Duration) error {
	if set == nil || ttl <= 0 {
		return fmt.Errorf("%w: lease set and positive ttl required", ErrInvalid)
	}
	var errs []error
	for i, l := range set.Leases {
		var renewed Lease
		err := m.store.Update(ctx, l.Device, func(cur Lease, present bool) (Lease, bool, error) {
			if !present || cur.Token != l.Token || cur.Holder != l.Holder {
				if present {
					return cur, true, &HeldError{Lease: cur}
				}
				return cur, false, fmt.Errorf("lease: %s was released", l.Device)
			}
			now := m.now().UTC()
			if cur.Expired(now) {
				return cur, true, fmt.Errorf("lease: %s expired", l.Device)
			}
			if expires := now.Add(ttl); expires.After(cur.Expires) {
				cur.Expires = expires
			}
			renewed = cur
			return cur, true, nil
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		set.Leases[i] = renewed
	}
	return errors.Join(errs...)
}

// Release deletes the leases of the set that are still held with the same
// token; a lease since taken over by another holder is left alone.
func (m *Manager) Release(ctx context.Context, set Set) error {
	var errs []error
	for _, l := range set.Leases {
		errs = append(errs, m.store.Update(ctx, l.Device, func(cur Lease, present bool) (Lease, bool, error) {
			if !present || cur.Token != l.Token || cur.Holder != l.Holder {
				return cur, present, nil
			}
			return Lease{}, false, nil
		}))
	}
	return errors.Join(errs...)
}

// Holders returns the live leases of devices, for status displays.
func (m *Manager) Holders(ctx context.Context, devices []string) ([]Lease, error) {
	now := m.now()
	var out []Lease
	for _, id := range devices {
		l, ok, err := m.store.Get(ctx, id)
		if err != nil {
			return out, err
		}
		if ok && !l.Expired(now) {
			out = append(out, l)
		}
	}
	return out, nil
}
