package journal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
)

// ErrNotFound reports a missing plan, approval set or execution.
var ErrNotFound = errors.New("journal: not found")

// Event is one audit entry.
type Event struct {
	At      time.Time       `json:"at"`
	Kind    string          `json:"kind"`
	Attempt string          `json:"attempt,omitempty"`
	Plan    string          `json:"plan"`
	Digest  evidence.Digest `json:"digest,omitempty"`
	Device  string          `json:"device,omitempty"`
	Actor   string          `json:"actor,omitempty"`
	Status  string          `json:"status,omitempty"`
	Code    string          `json:"code,omitempty"`
}

// Journal holds a standalone or per-attempt journal. It is safe for
// concurrent use. Open and StartAttempt return writable journals.
type Journal struct {
	db      *sql.DB
	now     func() time.Time
	attempt string
}

// SavePlan stores a plan and its audit entry atomically. An identical
// envelope may be presented repeatedly. A different one is rejected.
func (j *Journal) SavePlan(ctx context.Context, e change.Envelope, actor string) error {
	if err := e.CheckDigest(); err != nil {
		return err
	}
	body, err := encode(e)
	if err != nil {
		return err
	}
	return j.transact(ctx, func(tx *sql.Tx) error {
		old, _, err := j.plan(ctx, tx, e.Meta.ID)
		switch {
		case err == nil:
			if !bytes.Equal(old, body) {
				return errors.New("journal: conflicting plan identity")
			}
			return nil
		case !errors.Is(err, ErrNotFound):
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO plans VALUES(?,?,?,?)", j.attempt, e.Meta.ID, e.Digest, body); err != nil {
			return err
		}
		_, err = j.event(ctx, tx, Event{Kind: "plan", Plan: e.Meta.ID, Digest: e.Digest, Actor: actor}, string(e.Digest), true)
		return err
	})
}

// LoadPlan returns the private stored envelope for Codec.Decode. The plan
// ID, indexed digest and recomputed digest must agree before it leaves storage.
func (j *Journal) LoadPlan(ctx context.Context, planID string) ([]byte, error) {
	body, _, err := j.plan(ctx, j.db, planID)
	return body, err
}

// Plans returns the plan IDs in lexical order.
func (j *Journal) Plans() ([]string, error) {
	rows, err := j.db.QueryContext(context.Background(), "SELECT plan FROM plans WHERE attempt=? ORDER BY plan", j.attempt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ExecutionPlans lists plan IDs with recorded executions in lexical order.
func (j *Journal) ExecutionPlans(ctx context.Context) ([]string, error) {
	rows, err := j.db.QueryContext(ctx, "SELECT plan FROM executions WHERE attempt=?1 UNION SELECT plan FROM events WHERE attempt=?1 AND kind='execute' ORDER BY plan", j.attempt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Audit returns the audit entries in commit order.
func (j *Journal) Audit(ctx context.Context) ([]Event, error) {
	rows, err := j.db.QueryContext(ctx, "SELECT audit FROM events WHERE attempt=? AND audit IS NOT NULL ORDER BY sequence", j.attempt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return decodeRows[Event](rows)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (j *Journal) plan(ctx context.Context, q rowQuerier, id string) ([]byte, change.Envelope, error) {
	var body []byte
	var digest evidence.Digest
	var e change.Envelope
	err := q.QueryRowContext(ctx, `SELECT digest,CASE WHEN length(body)<=? THEN body END
 FROM plans WHERE attempt=? AND plan=?`, store.DefaultLimit, j.attempt, id).Scan(&digest, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, e, ErrNotFound
	}
	if err != nil {
		return nil, e, err
	}
	if json.Unmarshal(body, &e) != nil || e.Meta.ID != id || e.Digest != digest || e.CheckDigest() != nil {
		return nil, change.Envelope{}, errors.New("journal: invalid stored plan")
	}
	return body, e, nil
}

func (j *Journal) event(ctx context.Context, tx *sql.Tx, e Event, identity string, visible bool) (bool, error) {
	var body []byte
	if visible {
		e.At = j.now().UTC()
		var err error
		body, err = encode(e)
		if err != nil {
			return false, err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO events(attempt,kind,plan,device,identity,run,audit) VALUES(?,?,?,?,?,?,?)
        ON CONFLICT(attempt,kind,plan,device,identity) DO NOTHING`, j.attempt, e.Kind, e.Plan, e.Device, identity, e.Attempt, body)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func encode(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil || len(b) > store.DefaultLimit {
		return nil, errors.New("journal: invalid or oversized record")
	}
	return b, nil
}

func decodeRows[T any](rows *sql.Rows) ([]T, error) {
	var out []T
	total := 0
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		total += len(body)
		var v T
		if total > store.DefaultLimit || json.Unmarshal(body, &v) != nil {
			return nil, errors.New("journal: invalid or oversized record set")
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
