package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gatework/netops/v2/assess"
)

// Object identities and policy fingerprints belong only in private backups.
// Installation on first use allows reading earlier v1 environments unchanged.
const outcomeTable = `CREATE TABLE IF NOT EXISTS private_outcomes(
 collection_id TEXT NOT NULL, device_key TEXT NOT NULL, rule TEXT NOT NULL, subject TEXT NOT NULL,
 policy TEXT NOT NULL, status TEXT NOT NULL, severity TEXT NOT NULL, observation_id TEXT, observed_at TEXT NOT NULL,
 PRIMARY KEY(collection_id,device_key,rule,subject),
 FOREIGN KEY(collection_id,device_key) REFERENCES members,
 FOREIGN KEY(collection_id,device_key,observation_id) REFERENCES observations(collection_id,device_key,observation_id)
) WITHOUT ROWID`

// PublishOutcomes attaches object-level outcomes to the collection used for assessment.
// Repeating a write is safe only for the identical outcome and policy.
func PublishOutcomes(ctx context.Context, root, name, id string, rows []assess.Observation) error {
	if len(rows) == 0 {
		return nil
	}
	return PublishEvaluation(ctx, root, name, id, nil, rows)
}

func recordOutcomes(ctx context.Context, tx *sql.Tx, id string, rows []assess.Observation) error {
	if len(rows) == 0 {
		return nil
	}
	if err := exec(ctx, tx, outcomeTable); err != nil {
		return err
	}
	var previous int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM private_outcomes WHERE collection_id=?", id).Scan(&previous); err != nil {
		return fmt.Errorf("environment: count outcomes: %w", err)
	}
	if previous != 0 && previous != len(rows) {
		return errors.New("environment: changed evaluation size")
	}
	seen := make(map[[3]string]bool, len(rows))
	for _, o := range rows {
		if len(o.Evidence) > 0 {
			return errors.New("environment: evidence requires a versioned evaluation")
		}
		k := [3]string{o.DeviceKey, o.Rule, o.Subject}
		if seen[k] {
			return errors.New("environment: duplicate evaluation object")
		}
		seen[k] = true
		if o.Rule == "" || o.DeviceKey == "" || o.Subject == "" || o.Status == "" || id == "" {
			return errors.New("environment: missing outcome identity or status")
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO private_outcomes SELECT ?,?,?,?,?,?,?,nullif(?,''),?
     WHERE ?=0 OR EXISTS(SELECT 1 FROM private_outcomes WHERE collection_id=? AND device_key=? AND rule=? AND subject=?)
     ON CONFLICT(collection_id,device_key,rule,subject) DO UPDATE SET status=excluded.status
     WHERE policy=excluded.policy AND status=excluded.status AND severity=excluded.severity AND observation_id IS excluded.observation_id AND observed_at=excluded.observed_at`,
			id, o.DeviceKey, o.Rule, o.Subject, o.Policy, o.Status, o.Severity, o.ObservationID, utc(o.ObservedAt), previous, id, o.DeviceKey, o.Rule, o.Subject)
		if err != nil {
			return fmt.Errorf("environment: store outcome: %w", err)
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return errors.New("environment: conflicting outcome")
		}
	}
	return nil
}

// Outcomes reads a single assessment. Missing private evidence never means pass.
func Outcomes(ctx context.Context, path string, ref CollectionRef) ([]assess.Observation, error) {
	return OutcomesFor(ctx, path, ref, nil)
}

// OutcomesFor restricts replay to pinned device keys. A nil slice selects the
// whole evaluation. An empty non-nil slice never broadens to all devices.
func OutcomesFor(ctx context.Context, path string, ref CollectionRef, keys []string) ([]assess.Observation, error) {
	if keys != nil && len(keys) == 0 {
		return nil, ErrReplayUnavailable
	}
	return EvaluatedOutcomes(ctx, path, ref, "", keys)
}

// EvaluatedOutcomes selects a frozen assessment in the supplied private collection.
func EvaluatedOutcomes(ctx context.Context, path string, ref CollectionRef, id string, keys []string) ([]assess.Observation, error) {
	if keys != nil && len(keys) == 0 {
		return nil, ErrReplayUnavailable
	}
	var out []assess.Observation
	err := Read(ctx, path, func(db *sql.DB) error {
		var err error
		out, err = EvaluatedOutcomesInView(ctx, db, ref, id, keys)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// EvaluatedOutcomesInView replays one exact evaluation in a Read callback.
// Callers can join two evaluations and their history in a single generation.
func EvaluatedOutcomesInView(ctx context.Context, db *sql.DB, ref CollectionRef, id string, keys []string) ([]assess.Observation, error) {
	if keys != nil && len(keys) == 0 {
		return nil, ErrReplayUnavailable
	}
	var out []assess.Observation
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata,collections WHERE private=1 AND environment=? AND module=? AND collection_id=?)
`, ref.Environment, ref.Module, ref.ID).Scan(&ok); err != nil {
		return nil, fmt.Errorf("environment: assessment source: %w", err)
	}
	if !ok {
		return nil, ErrReplayUnavailable
	}
	source, args, err := evaluationSource(ctx, db, ref.ID, id)
	if err != nil {
		return nil, err
	}
	query := `SELECT device_key,rule,subject,policy,status,severity,coalesce(observation_id,''),observed_at,supporting_at,proofs FROM ` + source
	if keys != nil {
		raw, err := json.Marshal(keys)
		if err != nil {
			return nil, fmt.Errorf("environment: assessment identities: %w", err)
		}
		query += " AND device_key IN (SELECT value FROM json_each(?))"
		args = append(args, string(raw))
	}
	rows, err := db.QueryContext(ctx, query+" ORDER BY device_key,rule,subject", args...)
	if err != nil {
		return nil, fmt.Errorf("environment: outcomes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		o, err := readObservation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("environment: outcomes: %w", err)
	}
	if len(out) == 0 {
		if err := checkEmptyEvaluation(ctx, db, ref.ID, id, keys); err != nil {
			return nil, err
		}
		out = []assess.Observation{}
	}
	return out, nil
}

func readObservation(rows *sql.Rows) (assess.Observation, error) {
	var o assess.Observation
	var at, support, proofs string
	if err := rows.Scan(&o.DeviceKey, &o.Rule, &o.Subject, &o.Policy, &o.Status, &o.Severity, &o.ObservationID, &at, &support, &proofs); err != nil {
		return o, fmt.Errorf("environment: outcome: %w", err)
	}
	if err := observationClocks(&o, at, support); err != nil {
		return o, err
	}
	var err error
	o.Evidence, err = DecodeProofs(proofs)
	return o, err
}

func observationClocks(o *assess.Observation, at, support string) error {
	for i, stamp := range []string{at, support} {
		if stamp == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return errors.New("environment: invalid observation time")
		}
		if i == 0 {
			o.ObservedAt = t
		} else {
			o.SupportingAt = t
		}
	}
	return nil
}
