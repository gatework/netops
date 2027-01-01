package journal

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gatework/netops/v2/store/disk"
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
	hook, ok := ctx.Value(observerKey{}).(attemptObserver)
	if ok && (hook.plan != planDigest || hook.record == nil) {
		return nil, errors.New("journal: execution plan mismatch")
	}
	var id [16]byte
	rand.Read(id[:])
	ref := hex.EncodeToString(id[:])
	j, err := open(ctx, root, nil, true)
	if err != nil {
		return nil, err
	}
	if err := j.start(ctx, root, ref, planDigest); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	if ok {
		if err := hook.record(ref); err != nil {
			return nil, errors.Join(err, j.Close())
		}
	}
	j.attempt = ref
	return &Attempt{Journal: j, ID: ref, Plan: planDigest}, nil
}

// Keep the per-attempt directory available for the caller's own results.
func (j *Journal) start(ctx context.Context, root, id, plan string) error {
	dir := filepath.Join(root, "attempts")
	if err := disk.PrepareDir(dir); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(dir, id), 0700); err != nil {
		return err
	}
	if err := disk.SyncDir(dir); err != nil {
		return err
	}
	_, err := j.db.ExecContext(ctx, "INSERT INTO attempts VALUES(?,?)", id, plan)
	return err
}

// OpenAttempt opens an existing attempt read-only without creating state.
func OpenAttempt(ctx context.Context, root, id string) (*Attempt, error) {
	decoded, err := hex.DecodeString(id)
	if root == "" || err != nil || len(decoded) != 16 || hex.EncodeToString(decoded) != id {
		return nil, fmt.Errorf("%w: invalid attempt ID", ErrNotFound)
	}
	j, err := OpenExisting(ctx, root)
	if err != nil {
		return nil, err
	}
	var plan string
	err = j.db.QueryRowContext(ctx, "SELECT plan_digest FROM attempts WHERE id=?", id).Scan(&plan)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	} else if err == nil && plan == "" {
		err = errors.New("journal: empty attempt plan")
	}
	if err != nil {
		return nil, errors.Join(err, j.Close())
	}
	j.attempt = id
	return &Attempt{Journal: j, ID: id, Plan: plan}, nil
}

// AttemptCount reports how many attempts were started for a reviewed plan,
// including attempts that stopped before they reached an external index.
func (j *Journal) AttemptCount(ctx context.Context, planDigest string) (int, error) {
	if planDigest == "" {
		return 0, errors.New("journal: missing attempt plan")
	}
	var count int
	err := j.db.QueryRowContext(ctx, "SELECT count(*) FROM attempts WHERE plan_digest=?", planDigest).Scan(&count)
	return count, err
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

// VisitAttempts visits durable attempt bindings for an optional plan, including
// interrupted attempts without an external receipt. The standalone root row
// is excluded. The callback must not reenter this single-connection journal.
func (j *Journal) VisitAttempts(ctx context.Context, plan string, visit func(planDigest, id string) error) error {
	if visit == nil {
		return errors.New("journal: missing attempt visitor")
	}
	const query = `SELECT plan_digest, id FROM attempts
WHERE id<>'' AND (?='' OR plan_digest=?) ORDER BY plan_digest, id`
	rows, err := j.db.QueryContext(ctx, query, plan, plan)
	if err != nil {
		return fmt.Errorf("journal: list attempts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var digest, id string
		if err := rows.Scan(&digest, &id); err != nil {
			return fmt.Errorf("journal: read attempt: %w", err)
		}
		if digest == "" {
			return errors.New("journal: empty attempt plan")
		}
		if err := visit(digest, id); err != nil {
			return err
		}
	}
	return rows.Err()
}
