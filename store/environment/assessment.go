package environment

import (
	"context"
	"database/sql"
	"errors"
)

// RecordAssessment attaches rule outcomes to the collection whose observations
// were checked. Identical outcomes can be recorded again without duplicating a row.
func (s *DB) RecordAssessment(ctx context.Context, id string, rows []Finding) error {
	if id == "" {
		return errors.New("environment: missing assessed collection")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		for _, f := range rows {
			if f.Rule == "" || f.Status == "" {
				return errors.New("environment: missing rule or outcome")
			}
			if err := exec(ctx, tx, `INSERT INTO findings SELECT ?,?,nullif(?,''),?,?,? WHERE NOT EXISTS (SELECT 1 FROM findings WHERE collection_id=? AND device_key=? AND observation_id IS nullif(?,'') AND rule=? AND severity=? AND status=?)`, id, f.DeviceKey, f.ObservationID, f.Rule, f.Severity, f.Status, id, f.DeviceKey, f.ObservationID, f.Rule, f.Severity, f.Status); err != nil {
				return err
			}
		}
		return nil
	})
}

// PublishAssessment records the evaluated rules for an explicitly collected environment.
func PublishAssessment(ctx context.Context, root, name, id string, rows []Finding) error {
	return withWriter(ctx, root, name, func(db *DB) error {
		return db.RecordAssessment(ctx, id, rows)
	})
}
