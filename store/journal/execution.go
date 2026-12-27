package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
)

// Execution returns the journal for one device of one plan.
func (j *Journal) Execution(planID, deviceID string) apply.Journal {
	return execution{j: j, plan: planID, device: deviceID}
}

// Look up both sides of the commit. A lost receipt or event must not make
// a previous execution look unattempted. Point reads use the latest indexed
// sequence without walking the device's whole command history.
const receipt = `SELECT
 (SELECT CASE WHEN length(body)<=?4 THEN body ELSE X'' END FROM executions
   WHERE attempt=?1 AND plan=?2 AND device=?3),
 (SELECT identity FROM events WHERE kind='execute' AND attempt=?1 AND plan=?2 AND device=?3
   ORDER BY sequence DESC LIMIT 1)`

const allReceipts = `WITH devices AS (
 SELECT device FROM executions WHERE attempt=?1 AND plan=?2
 UNION SELECT device FROM events WHERE kind='execute' AND attempt=?1 AND plan=?2
)
SELECT CASE WHEN length(x.body)<=?3 THEN x.body END,
 (SELECT identity FROM events WHERE kind='execute' AND attempt=?1 AND plan=?2 AND device=d.device
  ORDER BY sequence DESC LIMIT 1)
FROM devices d LEFT JOIN executions x ON x.attempt=?1 AND x.plan=?2 AND x.device=d.device
ORDER BY d.device`

func decodeRecord(body []byte, digest evidence.Digest) (apply.Record, error) {
	var r apply.Record
	if len(body) > store.DefaultLimit || evidence.DigestOf(body) != digest || json.Unmarshal(body, &r) != nil {
		return apply.Record{}, errors.New("journal: invalid execution record")
	}
	return r, nil
}

// Record returns the last persisted record of a plan on a device.
func (j *Journal) Record(ctx context.Context, planID, deviceID string) (apply.Record, error) {
	return j.record(ctx, j.db, planID, deviceID)
}

// Records returns the last record for each device in device order.
func (j *Journal) Records(ctx context.Context, planID string) ([]apply.Record, error) {
	rows, err := j.db.QueryContext(ctx, allReceipts, j.attempt, planID, store.DefaultLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []apply.Record
	total := 0
	for rows.Next() {
		var body []byte
		var digest evidence.Digest
		if err := rows.Scan(&body, &digest); err != nil {
			return nil, err
		}
		total += len(body)
		if total > store.DefaultLimit {
			return nil, errors.New("journal: oversized execution records")
		}
		r, err := decodeRecord(body, digest)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (j *Journal) record(ctx context.Context, q rowQuerier, planID, deviceID string) (apply.Record, error) {
	var body []byte
	var digest sql.NullString
	if err := q.QueryRowContext(ctx, receipt, j.attempt, planID, deviceID, store.DefaultLimit).Scan(&body, &digest); err != nil {
		return apply.Record{}, err
	}
	if body == nil && !digest.Valid {
		return apply.Record{}, ErrNotFound
	}
	return decodeRecord(body, evidence.Digest(digest.String))
}

type execution struct {
	j            *Journal
	plan, device string
}

func (e execution) Write(ctx context.Context, r apply.Record) error {
	if e.plan == "" || e.device == "" || r.Identity.Device.ID != "" && r.Identity.Device.ID != e.device ||
		e.j.attempt == "" && r.Identity.PlanID != "" && r.Identity.PlanID != e.plan {
		return errors.New("journal: invalid execution key")
	}
	body, err := encode(r)
	if err != nil {
		return err
	}
	event := Event{
		Kind: "execute", Plan: e.plan, Device: e.device, Digest: r.Identity.PlanDigest,
		Attempt: r.Identity.Attempt, Status: string(r.Status), Code: string(r.Failure),
	}
	return e.j.transact(ctx, func(tx *sql.Tx) error {
		prior, err := e.j.record(ctx, tx, e.plan, e.device)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		exists := err == nil
		digest := evidence.DigestOf(body)
		fresh, err := e.j.event(ctx, tx, event, string(digest), r.Status.Final())
		if err != nil || !fresh {
			return err
		}
		if exists {
			if err := e.transition(ctx, tx, prior, r, digest); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO executions VALUES(?,?,?,?) ON CONFLICT(attempt,plan,device) DO UPDATE SET body=excluded.body`, e.j.attempt, e.plan, e.device, body)
		return err
	})
}

// A late close or lease failure may downgrade a successful execution.
// A delayed write must never reopen the attempt or erase an acknowledgement.
func (e execution) transition(ctx context.Context, tx *sql.Tx, prev, next apply.Record, digest evidence.Digest) error {
	if prev.Identity.Attempt != next.Identity.Attempt {
		if e.j.attempt != "" || !prev.Status.Final() {
			return errors.New("journal: overlapping executions")
		}
		var seen bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events WHERE kind='execute'
   AND attempt=? AND plan=? AND device=? AND run=? AND identity<>?)`, e.j.attempt, e.plan, e.device, next.Identity.Attempt, digest).Scan(&seen)
		if err != nil {
			return err
		}
		if seen {
			return errors.New("journal: superseded execution")
		}
		return nil
	}
	if prev.SaveReceipt != nil && (next.SaveReceipt == nil || *prev.SaveReceipt != *next.SaveReceipt) {
		return errors.New("journal: lost save receipt")
	}
	if prev.Identity.PlanDigest != next.Identity.PlanDigest || prev.Identity.Baseline != next.Identity.Baseline ||
		next.Acked < prev.Acked || !validCorrection(prev, next) ||
		(prev.Status == apply.StatusExecuting && next.Status == apply.StatusPlanned) {
		return errors.New("journal: conflicting execution transition")
	}
	// An unacknowledged intent may be cancelled before the device call.
	for i, step := range prev.Steps {
		if i == len(prev.Steps)-1 && !step.Acked && i == len(next.Steps) && (next.Status == apply.StatusFailed || next.Status == apply.StatusUncertain) {
			continue
		}
		if i >= len(next.Steps) || next.Steps[i].Stage != step.Stage || next.Steps[i].Name != step.Name || step.Acked && !next.Steps[i].Acked {
			return errors.New("journal: lost execution step")
		}
	}
	return nil
}

// A composite journal can report a failure after this store committed.
// Correct the receipt without turning a possibly sent write into a safe failure.
func validCorrection(prev, next apply.Record) bool {
	if !prev.Status.Final() || next.Status == apply.StatusUncertain {
		return true
	}
	return !prev.Sent() && !next.Sent() && prev.Status != apply.StatusUncertain && next.Status == apply.StatusFailed && next.Stage == apply.StageJournal
}
