package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gatework/netops/v2/assess"
)

// Versioned assessments coexist with the original single-assessment store.
// Source deletion cascades on retention, including deletion of raw observations.
const evaluationDDL = `
CREATE TABLE IF NOT EXISTS private_evaluation_headers(
 evaluation_id TEXT PRIMARY KEY, collection_id TEXT NOT NULL REFERENCES collections ON DELETE CASCADE,
 policy TEXT NOT NULL, UNIQUE(evaluation_id,collection_id,policy)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS evaluation_collection ON private_evaluation_headers(collection_id,evaluation_id);
CREATE TABLE IF NOT EXISTS private_evaluations(
 evaluation_id TEXT NOT NULL, collection_id TEXT NOT NULL, policy TEXT NOT NULL,
 device_key TEXT NOT NULL, rule TEXT NOT NULL, subject TEXT NOT NULL, status TEXT NOT NULL,
 severity TEXT NOT NULL, observation_id TEXT, observed_at TEXT NOT NULL, supporting_at TEXT NOT NULL,
 PRIMARY KEY(evaluation_id,device_key,rule,subject),
 FOREIGN KEY(evaluation_id,collection_id,policy) REFERENCES private_evaluation_headers(evaluation_id,collection_id,policy) ON DELETE CASCADE,
 FOREIGN KEY(collection_id,device_key) REFERENCES members ON DELETE CASCADE,
 FOREIGN KEY(collection_id,device_key,observation_id) REFERENCES observations(collection_id,device_key,observation_id) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS evaluation_lookup ON private_evaluations(collection_id,evaluation_id,severity,status);
CREATE TABLE IF NOT EXISTS private_evaluation_evidence(
 collection_id TEXT NOT NULL, evaluation_id TEXT NOT NULL, device_key TEXT NOT NULL, rule TEXT NOT NULL,
 subject TEXT NOT NULL, dimension TEXT NOT NULL, observation_id TEXT, observed_at TEXT NOT NULL, quality TEXT NOT NULL,
 PRIMARY KEY(evaluation_id,device_key,rule,subject,dimension),
 FOREIGN KEY(evaluation_id,device_key,rule,subject) REFERENCES private_evaluations ON DELETE CASCADE,
 FOREIGN KEY(collection_id,device_key,observation_id) REFERENCES observations(collection_id,device_key,observation_id) ON DELETE CASCADE
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS evaluation_evidence_collection ON private_evaluation_evidence(collection_id,device_key,observation_id);
CREATE VIEW IF NOT EXISTS private_evaluation_rows AS
 SELECT e.*, (SELECT json_group_array(json_object(
 'dimension',d.dimension,'observation_id',coalesce(d.observation_id,''),
 'quality',d.quality,'observed_at',nullif(d.observed_at,'')) ORDER BY d.dimension)
 FROM private_evaluation_evidence d
 WHERE d.evaluation_id=e.evaluation_id AND d.device_key=e.device_key AND d.rule=e.rule AND d.subject=e.subject) AS proofs
 FROM private_evaluations e;
`

// Versioned archives predating supporting observations have no secondary
// clock. Read them without writing and migrate only in a writer transaction.
func hasSupportingClock(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('private_evaluations') WHERE name='supporting_at')`).Scan(&ok)
	return ok, err
}

func installEvaluations(ctx context.Context, tx *sql.Tx) error {
	if err := exec(ctx, tx, evaluationDDL); err != nil {
		return err
	}
	clock, err := hasSupportingClock(ctx, tx)
	if err != nil {
		return err
	}
	if !clock {
		if err := exec(ctx, tx, "ALTER TABLE private_evaluations ADD COLUMN supporting_at TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	// Reject ambiguous pre-header data atomically instead of arbitrarily
	// selecting one collection or policy.
	return exec(ctx, tx, `INSERT INTO private_evaluation_headers(evaluation_id,collection_id,policy)
        SELECT DISTINCT evaluation_id,collection_id,policy FROM private_evaluations WHERE true ON CONFLICT(evaluation_id,collection_id,policy) DO NOTHING`)
}

// RegisterEvaluation binds an evaluation to one collection and policy, even
// when there are no rule outcomes. Repeating the same registration is safe.
func RegisterEvaluation(ctx context.Context, tx *sql.Tx, collection, id, policy string) error {
	if collection == "" || id == "" || policy == "" {
		return errors.New("environment: missing evaluation identity")
	}
	present, err := tablePresent(ctx, tx, "private_evaluation_evidence")
	if err != nil {
		return err
	}
	if !present {
		if err := installEvaluations(ctx, tx); err != nil {
			return err
		}
	}
	var batch, registered string
	err = tx.QueryRowContext(ctx, "SELECT collection_id,policy FROM private_evaluation_headers WHERE evaluation_id=?", id).Scan(&batch, &registered)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return exec(ctx, tx, "INSERT INTO private_evaluation_headers(collection_id,evaluation_id,policy) VALUES(?,?,?)", collection, id, policy)
	case err != nil:
		return fmt.Errorf("environment: evaluation lookup: %w", err)
	case batch != collection || registered != policy:
		return errors.New("environment: inconsistent evaluation collection or policy")
	}
	return nil
}

// IndexEvaluation saves one member of a frozen evaluation inside a producer's
// transaction. Producers derive evaluation IDs from the collection and policy.
// RegisterEvaluation also records an empty evaluation without inventing a row.
func IndexEvaluation(ctx context.Context, tx *sql.Tx, collection, id string, rows []assess.Observation) error {
	if id == "" || collection == "" {
		return errors.New("environment: missing evaluation identity")
	}
	if len(rows) == 0 {
		return nil
	}
	policy := rows[0].Policy
	for _, row := range rows {
		if row.Policy != policy {
			return errors.New("environment: inconsistent evaluation policy")
		}
	}
	if err := RegisterEvaluation(ctx, tx, collection, id, policy); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO private_evaluations VALUES(?,?,?,?,?,?,?,?,nullif(?,''),?,?)`)
	if err != nil {
		return fmt.Errorf("environment: prepare evaluation: %w", err)
	}
	defer stmt.Close()
	hasProofs := false
	for _, o := range rows {
		if o.DeviceKey == "" || o.Rule == "" || o.Subject == "" || o.Policy == "" || (o.Status != "unknown" && o.Status != "not_applicable" && (o.Status != "pass" && o.Status != "fail" || o.ObservedAt.IsZero() || o.ObservationID == "")) {
			return errors.New("environment: invalid evaluation observation")
		}
		if _, err := stmt.ExecContext(ctx, id, collection, o.Policy, o.DeviceKey, o.Rule, o.Subject, o.Status, o.Severity, o.ObservationID, utc(o.ObservedAt), utc(o.SupportingAt)); err != nil {
			return fmt.Errorf("environment: save evaluation: %w", err)
		}
		hasProofs = hasProofs || len(o.Evidence) != 0
	}
	if hasProofs {
		return indexProofs(ctx, tx, collection, id, rows)
	}
	return nil
}

func indexProofs(ctx context.Context, tx *sql.Tx, collection, id string, rows []assess.Observation) error {
	proofs, err := tx.PrepareContext(ctx, `INSERT INTO private_evaluation_evidence
 SELECT ?1,?2,?3,?4,?5,?6,nullif(?7,''),?8,?9
 WHERE (?7='' AND ?8='') OR EXISTS (SELECT 1 FROM observations
  WHERE collection_id=?1 AND device_key=?3 AND observation_id=?7 AND observed_at=?8)`)
	if err != nil {
		return fmt.Errorf("environment: prepare proofs: %w", err)
	}
	defer proofs.Close()
	for _, o := range rows {
		for _, p := range o.Evidence {
			if p.Dimension == "" || p.Quality == "" || ((o.Status == "pass" || o.Status == "fail") && p.Quality != "complete") ||
				(p.Quality == "complete" && (p.ObservationID == "" || p.ObservedAt.IsZero())) {
				return errors.New("environment: invalid evaluation proof")
			}
			result, err := proofs.ExecContext(ctx, collection, id, o.DeviceKey, o.Rule, o.Subject, p.Dimension, p.ObservationID, utc(p.ObservedAt), p.Quality)
			if err != nil {
				return fmt.Errorf("environment: save evaluation proof: %w", err)
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return errors.New("environment: evaluation proof does not match observation")
			}
		}
	}
	return nil
}

// Read a legacy versioned archive with an empty secondary clock. Tables
// created by RegisterEvaluation always have this column.
func versionedRows(ctx context.Context, q querier) (string, error) {
	clock, err := hasSupportingClock(ctx, q)
	if err != nil {
		return "", err
	}
	if clock {
		present, err := tablePresent(ctx, q, "private_evaluation_evidence")
		if err != nil {
			return "", err
		}
		if present {
			return "private_evaluation_rows", nil
		}
		return "(SELECT *, '' AS proofs FROM private_evaluations)", nil
	}
	return "(SELECT *, '' AS supporting_at, '' AS proofs FROM private_evaluations)", nil
}

// A legacy comparison may consume exactly one frozen assessment. Requiring an
// explicit ID on ambiguity prevents accidental comparisons across policies.
func evaluationSource(ctx context.Context, db *sql.DB, collection, id string) (string, []any, error) {
	legacy, err := tablePresent(ctx, db, "private_outcomes")
	if err != nil {
		return "", nil, err
	}
	if legacy {
		if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM private_outcomes WHERE collection_id=?)", collection).Scan(&legacy); err != nil {
			return "", nil, err
		}
	}
	versions, err := tablePresent(ctx, db, "private_evaluations")
	if err != nil {
		return "", nil, err
	}
	if versions {
		if id == "" {
			id, err = soleEvaluation(ctx, db, collection, legacy)
			if err != nil {
				return "", nil, err
			}
		}
		if id != "" {
			from, err := versionedRows(ctx, db)
			if err != nil {
				return "", nil, err
			}
			return from + " WHERE collection_id=? AND evaluation_id=?", []any{collection, id}, nil
		}
	}
	if !legacy || id != "" {
		return "", nil, ErrReplayUnavailable
	}
	return "(SELECT *, '' AS supporting_at, '' AS proofs FROM private_outcomes) WHERE collection_id=?", []any{collection}, nil
}

func soleEvaluation(ctx context.Context, db *sql.DB, collection string, legacy bool) (string, error) {
	headers, err := tablePresent(ctx, db, "private_evaluation_headers")
	if err != nil {
		return "", err
	}
	query := "SELECT count(DISTINCT evaluation_id),coalesce(min(evaluation_id),'') FROM private_evaluations WHERE collection_id=?"
	if headers {
		query = "SELECT count(*),coalesce(min(evaluation_id),'') FROM private_evaluation_headers WHERE collection_id=?"
	}
	var n int
	var id string
	if err := db.QueryRowContext(ctx, query, collection).Scan(&n, &id); err != nil {
		return "", err
	}
	if n > 1 || legacy && n > 0 {
		return "", ErrEvaluationRequired
	}
	return id, nil
}

// Only an explicitly registered empty evaluation can be replayed as an empty
// result. Missing evaluations or unmatched device filters stay unavailable.
func checkEmptyEvaluation(ctx context.Context, db *sql.DB, collection, id string, keys []string) error {
	headers, err := tablePresent(ctx, db, "private_evaluation_headers")
	if err != nil {
		return err
	}
	if !headers {
		return ErrReplayUnavailable
	}
	query := `SELECT EXISTS(SELECT 1 FROM private_evaluation_headers h WHERE collection_id=?1 AND (?2='' OR evaluation_id=?2)
        AND NOT EXISTS(SELECT 1 FROM private_evaluations o WHERE o.evaluation_id=h.evaluation_id)`
	args := []any{collection, id}
	if keys != nil {
		raw, err := json.Marshal(keys)
		if err != nil {
			return fmt.Errorf("environment: assessment identities: %w", err)
		}
		args = append(args, string(raw))
		query += " AND EXISTS(SELECT 1 FROM members WHERE collection_id=?1 AND device_key IN (SELECT value FROM json_each(?3)))"
	}
	var ok bool
	if err := db.QueryRowContext(ctx, query+")", args...).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrReplayUnavailable
	}
	return nil
}

// Missing and empty are distinct. Older archives can only identify a
// version by its observations, so require exactly one binding for each ID.
func comparisonQuery(ctx context.Context, tx *sql.Tx, before, after string) (string, error) {
	headers, err := tablePresent(ctx, tx, "private_evaluation_headers")
	if err != nil {
		return "", err
	}
	query := "SELECT count(*) FROM private_evaluation_headers WHERE evaluation_id IN (?,?)"
	if !headers {
		available, err := tablePresent(ctx, tx, "private_evaluations")
		if err != nil {
			return "", err
		}
		if !available {
			return "", ErrReplayUnavailable
		}
		query = `SELECT count(*) FROM (SELECT evaluation_id FROM private_evaluations WHERE evaluation_id IN (?,?)
            GROUP BY evaluation_id HAVING count(DISTINCT collection_id)=1 AND count(DISTINCT policy)=1)`
	}
	var n int
	if err := tx.QueryRowContext(ctx, query, before, after).Scan(&n); err != nil {
		return "", err
	}
	if n != 2 {
		return "", ErrReplayUnavailable
	}
	source, err := versionedRows(ctx, tx)
	if err != nil {
		return "", err
	}
	return "SELECT evaluation_id,device_key,rule,subject,policy,status,observed_at,supporting_at,proofs FROM " + source + " WHERE evaluation_id IN (?,?) ORDER BY device_key,rule,subject", nil
}

// DecodeProofs restores the independent clocks of a private evaluation row.
// Older stores have no such rows and remain readable without schema writes.
func DecodeProofs(data string) ([]assess.Proof, error) {
	if data == "" || data == "[]" {
		return nil, nil
	}
	var proofs []assess.Proof
	if err := json.Unmarshal([]byte(data), &proofs); err != nil {
		return nil, fmt.Errorf("environment: invalid proofs: %w", err)
	}
	return proofs, nil
}

// ErrEvaluationRequired indicates a batch assessed under multiple policies.
var ErrEvaluationRequired = errors.New("environment: specify evaluation_id")
