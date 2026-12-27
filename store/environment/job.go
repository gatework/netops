package environment

import (
	"context"
	"errors"
	"os"
	"sync"
)

type jobKey struct{}
type jobStore struct{ path, name string }
type jobHolds struct {
	owner   string
	mu      sync.Mutex
	byStore map[jobStore][]Hold
}

// WithJobHolds protects each publication in its own acquisition transaction.
// After the worker has joined and its terminal receipt is durable, call release
// with a fresh deadline. A crash leaves holds available for operator recovery.
func WithJobHolds(ctx context.Context, owner string) (context.Context, func(context.Context) error) {
	j := &jobHolds{owner: owner, byStore: make(map[jobStore][]Hold)}
	return context.WithValue(ctx, jobKey{}, j), j.release
}

func (j *jobHolds) hold(id string) Hold { return Hold{CollectionID: id, Kind: "job", Owner: j.owner} }

func (j *jobHolds) committed(db *DB, id string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	k := jobStore{db.path, db.name}
	j.byStore[k] = append(j.byStore[k], j.hold(id))
}

func (j *jobHolds) release(ctx context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for k, holds := range j.byStore {
		if _, err := os.Stat(k.path); err != nil {
			return err
		}
		db, err := OpenWriter(ctx, k.path, k.name)
		if err != nil {
			return err
		}
		if err = errors.Join(db.SetHolds(ctx, holds, false), db.Close()); err != nil {
			return err
		}
		delete(j.byStore, k)
	}
	return nil
}
