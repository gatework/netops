package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
)

// LoadMember reconstructs the verified evidence for a device in a pinned run.
// Public exports omit the private commands and bodies needed for replay.
func LoadMember(ctx context.Context, path, id, key string) (Member, error) {
	var m Member
	err := Read(ctx, path, func(db *sql.DB) (err error) { m, err = loadMember(ctx, db, id, key); return err })
	if err != nil {
		return Member{}, err
	}
	return m, nil
}

// CurrentMembers reads the most recent acquisition of each selected device in
// a module in one stable generation. An empty selection includes all known
// identities. A failed latest observation retains its failure instead of silently
// returning an older success. Equal times select the greatest collection ID.
func CurrentMembers(ctx context.Context, path, module string, targets []device.Device) ([]Member, error) {
	keys := make(map[string]bool, len(targets))
	for _, d := range targets {
		keys[cache.DeviceKey(d, d.Labels["view"])] = true
	}
	var out []Member
	err := Read(ctx, path, func(db *sql.DB) error {
		refs, err := currentMemberRefs(ctx, db, module, keys)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			m, err := loadMember(ctx, db, ref[0], ref[1])
			if err != nil {
				return err
			}
			out = append(out, m)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func currentMemberRefs(ctx context.Context, db *sql.DB, module string, keys map[string]bool) ([][2]string, error) {
	rows, err := db.QueryContext(ctx, `WITH ranked AS (
		  SELECT collection_id,device_key,row_number() OVER(PARTITION BY device_key ORDER BY coalesce(nullif(finished_at,''),started_at) DESC,collection_id DESC) AS rn
		  FROM members JOIN collections USING(collection_id) WHERE module=?
		) SELECT collection_id,device_key FROM ranked WHERE rn=1 ORDER BY device_key`, module)
	if err != nil {
		return nil, fmt.Errorf("environment: list current members: %w", err)
	}
	defer rows.Close()
	var refs [][2]string
	for rows.Next() {
		var ref [2]string
		if err = rows.Scan(&ref[0], &ref[1]); err != nil {
			return nil, fmt.Errorf("environment: scan current member: %w", err)
		}
		if len(keys) == 0 || keys[ref[1]] {
			refs = append(refs, ref)
		}
	}
	return refs, errors.Join(rows.Err())
}

// Legacy imports may carry only dimension summaries. Preserve these for
// callers reporting gaps, but never ignore a conflicting command witness.
func loadMember(ctx context.Context, db *sql.DB, id, key string) (Member, error) {
	v, err := loadVerifiedMember(ctx, db, id, key)
	if errors.Is(err, ErrUnattestedCommand) && !hasCommandReceipts(v.Receipt) {
		return v.Member, nil
	}
	if err != nil {
		return Member{}, err
	}
	return v.Member, nil
}

func hasCommandReceipts(r cache.Receipt) bool {
	for _, dim := range r.Dimensions {
		if len(dim.Commands) != 0 {
			return true
		}
	}
	return false
}

// Verify identities and proofs on every replay path, in the same SQLite
// generation as the raw bytes. Never derive a receipt from those bytes.
func loadVerifiedMember(ctx context.Context, db *sql.DB, id, key string) (VerifiedMember, error) {
	var v VerifiedMember
	m, err := readMember(ctx, db, id, key)
	if err != nil {
		return v, err
	}
	v.Member = m
	if m.Receipt.DeviceKey() != key {
		if m.Receipt.Device.ID == "" && !m.Receipt.Device.Mgmt.IsValid() && !hasCommandReceipts(m.Receipt) {
			return v, ErrUnattestedCommand
		}
		return VerifiedMember{}, integrityError("receipt_identity_mismatch")
	}
	v.Proofs, err = MatchCommands(m.Receipt, m.Capture)
	return v, err
}

func readMember(ctx context.Context, db *sql.DB, id, key string) (Member, error) {
	var m Member
	var device, receipt []byte
	if err := db.QueryRowContext(ctx, "SELECT device_json,receipt_json,prompt FROM private_members WHERE collection_id=? AND device_key=?", id, key).Scan(&device, &receipt, &m.Capture.Prompt); err != nil {
		return m, fmt.Errorf("environment: replay member: %w", err)
	}
	if err := json.Unmarshal(device, &m.Device); err != nil {
		return m, fmt.Errorf("environment: replay identity: %w", err)
	}
	if err := json.Unmarshal(receipt, &m.Receipt); err != nil {
		return m, fmt.Errorf("environment: replay receipt: %w", err)
	}
	if cache.DeviceKey(m.Device, m.Device.Labels["view"]) != key {
		return m, integrityError("replay_identity_mismatch")
	}
	m.Capture.Host, m.Capture.DeviceKey = m.Device.Mgmt, key
	rows, err := db.QueryContext(ctx, `SELECT o.observation_id,o.status,o.sequence,o.command_sha256,o.observed_at,o.body_sha256,o.bytes,p.command,p.prompt,p.prompt_before,p.prompt_after,p.duration_ns,p.failure,b.body FROM observations o LEFT JOIN private_outputs p USING(observation_id) LEFT JOIN bodies b ON b.digest=p.digest WHERE o.collection_id=? AND o.device_key=? ORDER BY o.sequence`, id, key)
	if err != nil {
		return m, fmt.Errorf("environment: replay commands: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		o, err := loadOutput(rows, id, key, len(m.Capture.Outputs))
		if err != nil {
			return m, err
		}
		m.Capture.Outputs = append(m.Capture.Outputs, o)
	}
	return m, errors.Join(rows.Err())
}

func loadOutput(rows *sql.Rows, id, key string, pos int) (capture.Output, error) {
	var o capture.Output
	var n, size int
	var observation, status, cmdDigest, digest, at string
	var before, after *string
	if err := rows.Scan(&observation, &status, &n, &cmdDigest, &at, &digest, &size, &o.Command, &o.Prompt, &before, &after, &o.Duration, &o.Failure, &o.Raw); err != nil {
		return o, fmt.Errorf("environment: read command: %w", err)
	}
	expected := "complete"
	if !o.OK() {
		expected = "failed"
	}
	if observation != ObservationID(id, key, pos) || status != expected || n != pos || size != len(o.Raw) || string(o.Digest()) != digest || string(evidence.DigestString(o.Command)) != cmdDigest || (before == nil) != (after == nil) {
		return o, integrityError("observation_integrity_mismatch")
	}
	if before != nil {
		o.RecordedPrompts = &capture.Prompts{Before: *before, After: *after}
	}
	if at != "" {
		var err error
		o.RecordedAt, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return o, fmt.Errorf("environment: observed timestamp: %w", err)
		}
	}
	return o, nil
}
