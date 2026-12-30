package environment

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/gatework/netops/v2/evidence"
)

// SQLite also executes ON DELETE CASCADE for dependents we don't own.
// Refuse a new dependency before preview and again in the retiring transaction.
func checkHistoryReferences(ctx context.Context, q querier) error {
	registered, err := tablePresent(ctx, q, "private_index_tables")
	if err != nil {
		return err
	}
	extensions := ""
	if registered {
		extensions = " UNION SELECT i.name FROM private_index_tables i JOIN sqlite_schema s ON s.type='table' AND i.name=s.name AND i.ddl=s.sql"
	}
	unknown := `WITH managed(name) AS (VALUES
	 ('collections'),('members'),('coverage'),('observations'),('private_outputs'),
	 ('bodies'),('private_members'),('collection_hash'),('locations'),('scoped_locations'),('location_vlans'),
	 ('findings'),('private_config_cutoff_v2'),('private_config_pending_v3'),('private_config_samples_v2'),('private_config_samples_v1'),('private_config_samples_v3'),('private_outcomes'),('private_evaluations'),('private_evaluation_evidence'),('private_evaluation_headers'),('private_handoffs')` + extensions + `)
	 SELECT EXISTS(SELECT 1 FROM sqlite_schema s JOIN pragma_foreign_key_list(s.name) fk
	 WHERE s.type='table' AND lower(fk."table") IN managed
	 AND lower(s.name) NOT IN managed AND lower(s.name)<>'private_collection_holds')`
	var found bool
	if err := q.QueryRowContext(ctx, unknown).Scan(&found); err != nil {
		return err
	}
	if found {
		return integrityError("unknown_history_dependency")
	}
	return nil
}

// Stream projections in the same snapshot as the receipt and the replay checks.
// Old databases without projections require no schema changes.
func verifyProjections(ctx context.Context, db *sql.DB, name string) error {
	ok, err := tablePresent(ctx, db, "private_handoffs")
	if err != nil || !ok {
		return err
	}
	rows, err := db.QueryContext(ctx, `SELECT module,collection_id,device_key,p.receipt_json,h.payload,h.digest
	FROM private_handoffs h JOIN private_members p USING(collection_id,device_key)
	JOIN collections USING(collection_id)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		ref := CollectionRef{Environment: name}
		var key, digest string
		var receipt, payload []byte
		if err := rows.Scan(&ref.Module, &ref.ID, &key, &receipt, &payload, &digest); err != nil {
			return err
		}
		if !json.Valid(payload) || string(projectionDigest(ref, key, receipt, payload)) != digest {
			return integrityError("projection_integrity_mismatch")
		}
	}
	return rows.Err()
}

// A copy can retain a collection's original digest but lose complete members
// and all their descendants without violating any foreign keys. Bind the plan
// to what can actually be replayed. VerifyHistory checks the private witness,
// projection and body digests against their bytes, so no BLOB is duplicated
// here. Read in key order rather than sorting serialized receipts or bodies.
func hashReplayEvidence(ctx context.Context, q historyReader, h *evidence.Hasher, ids string) error {
	const selected = " IN (SELECT value FROM json_each(?))"
	records := []struct {
		label, optional, query string
	}{
		{"configuration_cutoff", "private_config_cutoff_v2", `SELECT json_array(collection_id,cutoff)
 FROM private_config_cutoff_v2 WHERE collection_id` + selected + ` ORDER BY collection_id`},
		{"configuration", "private_config_samples_v2", `SELECT json_array(collection_id,device_key,observed_at,normalized,rule,first_at,version_id,cmd)
 FROM private_config_samples_v2 WHERE collection_id` + selected + ` ORDER BY collection_id,device_key`},
		{"configuration", "private_config_samples_v3", `SELECT json_array(collection_id,device_key,observed_at,normalized,rule,first_at,version_id,cmd)
 FROM private_config_samples_v3 WHERE collection_id` + selected + ` ORDER BY collection_id,device_key`},
		{"member", "", `SELECT json_array(m.collection_id,m.device_key,m.source,m.failure,p.witness_sha256)
 FROM members m LEFT JOIN private_members p USING(collection_id,device_key)
 WHERE m.collection_id` + selected + ` ORDER BY m.collection_id,m.device_key`},
		{"coverage", "", `SELECT json_array(collection_id,device_key,dimension,status,source,observed_at)
 FROM coverage WHERE collection_id` + selected + ` ORDER BY collection_id,device_key,dimension`},
		{"observation", "", `SELECT json_array(o.collection_id,o.device_key,o.sequence,o.observation_id,
 o.command_sha256,o.observed_at,o.status,o.body_sha256,o.bytes,p.digest,p.prompt,p.prompt_before,p.prompt_after,p.duration_ns,p.failure)
 FROM observations o LEFT JOIN private_outputs p USING(observation_id)
 WHERE o.collection_id` + selected + ` ORDER BY o.collection_id,o.device_key,o.sequence`},
		{"handoff", "private_handoffs", `SELECT json_array(collection_id,device_key,digest)
 FROM private_handoffs WHERE collection_id` + selected + ` ORDER BY collection_id,device_key`},
		{"location", "", `SELECT json_array(collection_id,device_key,observation_id,subject,kind,location,observed_at)
 FROM locations WHERE collection_id` + selected + ` ORDER BY 1`},
		{"location_vlan", "location_vlans", `SELECT json_array(collection_id,device_key,observation_id,subject,kind,location,observed_at,region,vrf,vni,vlan)
 FROM scoped_locations JOIN location_vlans USING(location_id) WHERE collection_id` + selected + ` ORDER BY 1`},
		{"scoped_location", "scoped_locations", `SELECT json_array(collection_id,device_key,observation_id,subject,kind,location,observed_at,region,vrf,vni)
 FROM scoped_locations WHERE collection_id` + selected + ` ORDER BY 1`},
	}
	for _, record := range records {
		if record.optional != "" {
			present, err := tablePresent(ctx, q, record.optional)
			if err != nil {
				return err
			}
			if !present {
				continue
			}
		}
		if err := hashHistoryRows(ctx, q, h, ids, record.label, record.query); err != nil {
			return err
		}
	}
	return nil
}

func hashHistoryRows(ctx context.Context, q historyReader, h *evidence.Hasher, ids, label, query string) error {
	return hashOrderedRows(ctx, q, h, label, query, ids)
}

func hashOrderedRows(ctx context.Context, q historyReader, h *evidence.Hasher, label, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return err
		}
		h.String(label, data)
	}
	return rows.Err()
}
