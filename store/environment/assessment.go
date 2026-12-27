package environment

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gatework/netops/v2/assess"
)

// RecordAssessment attaches rule outcomes to the collection whose observations
// were checked. Identical outcomes can be recorded again without duplicating a row.
func (s *DB) RecordAssessment(ctx context.Context, id string, rows []Finding) error {
	return s.Write(ctx, func(tx *sql.Tx) error { return recordAssessment(ctx, tx, id, rows) })
}

func recordAssessment(ctx context.Context, tx *sql.Tx, id string, rows []Finding) error {
	if id == "" {
		return errors.New("environment: missing assessed collection")
	}
	for _, f := range rows {
		if f.Rule == "" || f.Status == "" {
			return errors.New("environment: missing rule or outcome")
		}
		if err := exec(ctx, tx, `INSERT INTO findings SELECT ?,?,nullif(?,''),?,?,? WHERE NOT EXISTS (SELECT 1 FROM findings WHERE collection_id=? AND device_key=? AND observation_id IS nullif(?,'') AND rule=? AND severity=? AND status=?)`, id, f.DeviceKey, f.ObservationID, f.Rule, f.Severity, f.Status, id, f.DeviceKey, f.ObservationID, f.Rule, f.Severity, f.Status); err != nil {
			return err
		}
	}
	return nil
}

// PublishAssessment records the evaluated rules for an explicitly collected environment.
func PublishAssessment(ctx context.Context, root, name, id string, rows []Finding) error {
	return withWriter(ctx, root, name, func(db *DB) error {
		return db.RecordAssessment(ctx, id, rows)
	})
}

// PublishEvaluation atomically attaches both the public summary and private
// object-level evidence. A conflicting repeat rolls back both writes.
func PublishEvaluation(ctx context.Context, root, name, id string, findings []Finding, objects []assess.Observation) error {
	return withWriter(ctx, root, name, func(db *DB) error {
		return db.Write(ctx, func(tx *sql.Tx) error {
			if err := recordAssessment(ctx, tx, id, findings); err != nil {
				return err
			}
			return recordOutcomes(ctx, tx, id, objects)
		})
	})
}
