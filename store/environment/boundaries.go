package environment

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store"
)

// A pending execution survives process failure and cannot be cleared by an
// unrelated attempt. Only a completed report or a verified recovery seals it.
type changeBoundary struct {
	Pending map[string]bool `json:"pending,omitempty"`
	After   time.Time       `json:"after,omitzero"`
}

// Boundaries affects current evidence only. Fixed snapshots retain their
// historical meaning and are deliberately not consulted here.
type Boundaries map[string]changeBoundary

const boundaryFile = "observation-boundaries.json"

func readBoundaries(ctx context.Context, s *store.Store) (Boundaries, error) {
	current := make(Boundaries)
	data, err := s.Read(ctx, boundaryFile, store.DefaultLimit)
	if errors.Is(err, store.ErrNotFound) {
		return current, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &current); err != nil || current == nil {
		return nil, errors.New("environment: invalid observation boundaries")
	}
	return current, nil
}

// ReadBoundaries opens an existing environment without creating any directories.
func ReadBoundaries(ctx context.Context, root string) (Boundaries, error) {
	if root == "" {
		return Boundaries{}, nil
	}
	s, err := store.OpenExisting(root)
	if errors.Is(err, fs.ErrNotExist) {
		return Boundaries{}, nil
	}
	if err != nil {
		return nil, err
	}
	return readBoundaries(ctx, s)
}

// RecordChangeBoundary marks the reviewed write set pending before any possible send.
// A nonzero end seals only this attempt. Empty end and non-nil affected are
// never used together. A nil affected set at completion is conservative.
func RecordChangeBoundary(ctx context.Context, root, attempt string, devices []device.Device, end time.Time, affected map[string]bool) error {
	if root == "" || attempt == "" {
		return errors.New("environment: missing change binding")
	}
	s, err := store.Open(root)
	if err != nil {
		return err
	}
	lock, err := s.Lock(ctx, boundaryFile, 5*time.Second)
	if err != nil {
		return err
	}
	defer lock.Close()
	index, err := readBoundaries(ctx, s)
	if err != nil {
		return err
	}
	for _, d := range devices {
		key := cache.DeviceKey(d, d.Labels["view"])
		row := index[key]
		if end.IsZero() {
			if row.Pending == nil {
				row.Pending = map[string]bool{}
			}
			row.Pending[attempt] = true
		} else {
			if !row.Pending[attempt] {
				continue
			}
			delete(row.Pending, attempt)
			if (affected == nil || affected[d.Mgmt.String()]) && end.After(row.After) {
				row.After = end.UTC()
			}
		}
		if len(row.Pending) == 0 && row.After.IsZero() {
			delete(index, key)
		} else {
			index[key] = row
		}
	}
	_, err = s.WriteJSONLimit(ctx, boundaryFile, index, store.DefaultLimit)
	return err
}

// Reason reports why an observation cannot represent current state.
// A zero observation time cannot establish that a change was superseded.
func (b Boundaries) Reason(key string, observedAt time.Time) string {
	row, ok := b[key]
	switch {
	case !ok:
		return ""
	case len(row.Pending) > 0:
		return "change_pending"
	case !observedAt.After(row.After):
		return "change_invalidated"
	default:
		return ""
	}
}

// Check rejects the entire capture if one command predates a write.
func (b Boundaries) Check(d device.Device, c capture.Capture) error {
	key := cache.DeviceKey(d, d.Labels["view"])
	if _, ok := b[key]; !ok {
		return nil
	}
	var oldest time.Time
	for i, o := range c.Outputs {
		if i == 0 || o.RecordedAt.Before(oldest) {
			oldest = o.RecordedAt
		}
	}
	switch reason := b.Reason(key, oldest); reason {
	case "change_pending":
		return failure.New(failure.CodeIncomplete, "environment: execution unresolved").Because(reason)
	case "change_invalidated":
		return failure.New(failure.CodeDrifted, "environment: pre-change evidence").Because(reason)
	}
	return nil
}
