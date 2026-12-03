package journal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/gatework/netops/store"
)

// Attempt keeps the executions of one invocation together, even if the same
// plan is applied again. ID is safe to display before the first device opens.
type Attempt struct {
	*Journal
	ID   string
	Plan string
}

// StartAttempt durably binds a new attempt ID to the reviewed plan digest.
func StartAttempt(ctx context.Context, root, planDigest string) (*Attempt, error) {
	if root == "" || planDigest == "" {
		return nil, errors.New("journal: attempt requires a root and plan digest")
	}
	var id [16]byte
	rand.Read(id[:])
	ref := hex.EncodeToString(id[:])
	j, err := Open(filepath.Join(root, "attempts", ref), nil)
	if err != nil {
		return nil, err
	}
	if _, err := j.st.WriteJSON(ctx, "plan.json", planDigest); err != nil {
		return nil, err
	}
	if hook, ok := ctx.Value(observerKey{}).(attemptObserver); ok {
		if hook.plan != planDigest {
			return nil, errors.New("journal: execution plan mismatch")
		}
		if err := hook.record(ref); err != nil {
			return nil, err
		}
	}
	return &Attempt{Journal: j, ID: ref, Plan: planDigest}, nil
}

// OpenAttempt opens an existing attempt without creating state.
func OpenAttempt(ctx context.Context, root, id string) (*Attempt, error) {
	decoded, err := hex.DecodeString(id)
	if root == "" || err != nil || len(decoded) != 16 || hex.EncodeToString(decoded) != id {
		return nil, fmt.Errorf("%w: invalid attempt ID", ErrNotFound)
	}
	st, err := store.OpenExisting(filepath.Join(root, "attempts", id))
	if err != nil {
		return nil, err
	}
	var plan string
	if err := st.ReadJSON(ctx, "plan.json", 4096, &plan); err != nil {
		return nil, err
	}
	if plan == "" {
		return nil, errors.New("journal: empty attempt plan")
	}
	return &Attempt{Journal: &Journal{st: st, now: time.Now}, ID: id, Plan: plan}, nil
}

type observerKey struct{}

type attemptObserver struct {
	plan   string
	record func(string) error
}

// WithAttemptObserver requires the caller to persist the link to an external
// authorization before StartAttempt releases the native journal for writing.
func WithAttemptObserver(ctx context.Context, plan string, record func(string) error) context.Context {
	return context.WithValue(ctx, observerKey{}, attemptObserver{plan: plan, record: record})
}
