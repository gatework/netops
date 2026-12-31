package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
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
// a module in one stable generation. Only nil selects all known identities.
// An explicitly empty selection reads none. A failed latest observation retains its failure instead of silently
// returning an older success. Equal times select the greatest collection ID.
func CurrentMembers(ctx context.Context, path, module string, targets []device.Device) ([]Member, error) {
	rows, err := CurrentMembersFor(ctx, path, module, targets, nil)
	if err != nil {
		return nil, err
	}
	var out []Member
	for _, row := range rows {
		if row.Err != nil {
			return nil, row.Err
		}
		out = append(out, row.Member)
	}
	return out, nil
}

// MemberRead is the newest eligible acquisition reference for one identity.
// A corrupt member has Err and no evidence; it never selects an older success.
type MemberRead struct {
	Member
	DeviceKey    string
	CollectionID string
	// ObservationIDs parallels Capture.Outputs and preserves physical positions
	// when filters omit earlier responses from the same acquisition.
	ObservationIDs []string
	Err            error
}

// CurrentMembersFor reads in one stable SQLite generation. It selects the
// latest attempt before filtering command bodies, so an absent dimension in
// the latest attempt cannot resurrect history. Commands (if supplied) specify
// the exact probes for domains whose receipt groups several dimensions.
// A nil target slice selects all identities. A non-nil empty slice selects none.
// With no dimensions or commands all command bodies are verified and returned.
func CurrentMembersFor(ctx context.Context, path, module string, targets []device.Device, dims []evidence.Dimension, commands ...string) ([]MemberRead, error) {
	if targets != nil && len(targets) == 0 {
		return []MemberRead{}, ctx.Err()
	}
	keys := make([]string, len(targets))
	for i, d := range targets {
		keys[i] = cache.DeviceKey(d, d.Labels["view"])
	}
	var out []MemberRead
	err := Read(ctx, path, func(db *sql.DB) error {
		refs, err := currentMemberRefs(ctx, db, module, keys)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if err := ctx.Err(); err != nil {
				return err
			}
			selection := memberSelection{dims: dims, commands: commands}
			v, err := loadMemberFor(ctx, db, ref[0], ref[1], &selection)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				v = VerifiedMember{}
			}
			out = append(out, MemberRead{Member: v.Member, CollectionID: ref[0], ObservationIDs: selection.ids, DeviceKey: ref[1], Err: err})
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func currentMemberRefs(ctx context.Context, db *sql.DB, module string, keys []string) ([][2]string, error) {
	// json_each binds any number of inventory keys as one parameter. Separate
	// statements avoid a disjunction that defeats the device-key index.
	const history = `WITH ranked AS (
 SELECT collection_id,device_key,row_number() OVER(PARTITION BY device_key ORDER BY coalesce(nullif(finished_at,''),started_at) DESC,collection_id DESC) AS rn
 FROM members JOIN collections USING(collection_id) WHERE module=?`
	const latest = `) SELECT collection_id,device_key FROM ranked WHERE rn=1 ORDER BY device_key`
	var rows *sql.Rows
	var err error
	if len(keys) == 0 {
		rows, err = db.QueryContext(ctx, history+latest, module)
	} else {
		names, encodeErr := json.Marshal(keys)
		if encodeErr != nil {
			return nil, encodeErr
		}
		rows, err = db.QueryContext(ctx, history+` AND device_key IN (SELECT value FROM json_each(?))`+latest, module, string(names))
	}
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
		refs = append(refs, ref)
	}
	return refs, errors.Join(rows.Err())
}

func loadMember(ctx context.Context, db *sql.DB, id, key string) (Member, error) {
	v, err := loadVerifiedMember(ctx, db, id, key)
	return v.Member, err
}

// Verify identities and proofs on every replay path, in the same SQLite
// generation as the raw bytes. Never derive a receipt from those bytes.
func loadVerifiedMember(ctx context.Context, db *sql.DB, id, key string) (VerifiedMember, error) {
	return loadMemberFor(ctx, db, id, key, nil)
}

// ReadReceipt verifies the pinned private member header in an existing Read
// callback. It never fetches command bodies. Use LoadMember or PinnedMember
// before interpreting any facts from those bodies.
func ReadReceipt(ctx context.Context, db *sql.DB, id, key string) (cache.Receipt, error) {
	m, err := readMemberHeader(ctx, db, id, key)
	if err != nil {
		return cache.Receipt{}, err
	}
	return m.Receipt, nil
}

const headerColumns = "p.device_json,p.receipt_json,p.prompt,p.witness_sha256,m.source,m.failure," + coverageIndex

type memberHeader struct {
	device, receipt, coverage []byte
	prompt, source, failure   string
	digest                    evidence.Digest
}

func (h *memberHeader) columns() []any {
	return []any{&h.device, &h.receipt, &h.prompt, &h.digest, &h.source, &h.failure, &h.coverage}
}

const headerQuery = "SELECT " + headerColumns + " FROM private_members p JOIN members m USING(collection_id,device_key) WHERE collection_id=? AND device_key=?"

func readMemberHeader(ctx context.Context, db historyReader, id, key string) (Member, error) {
	var h memberHeader

	if err := db.QueryRowContext(ctx, headerQuery, id, key).Scan(h.columns()...); err != nil {
		return Member{}, fmt.Errorf("environment: replay member: %w", err)
	}
	return h.verify(id, key)
}

// Replays, current reads and rotation must authenticate exactly the same bytes.
func (h *memberHeader) verify(id, key string) (Member, error) {
	var m Member
	m.Capture.Prompt = h.prompt
	if err := json.Unmarshal(h.device, &m.Device); err != nil {
		return Member{}, integrityError("invalid_identity")
	}
	if err := json.Unmarshal(h.receipt, &m.Receipt); err != nil {
		return Member{}, integrityError("invalid_receipt")
	}
	if string(m.Receipt.Source) != h.source || string(m.Receipt.Failure) != h.failure {
		return Member{}, integrityError("member_summary_mismatch")
	}
	if cache.DeviceKey(m.Device, m.Device.Labels["view"]) != key {
		return Member{}, integrityError("replay_identity_mismatch")
	}
	if m.Receipt.DeviceKey() != key || !m.Receipt.BatchStored {
		return Member{}, integrityError("receipt_identity_mismatch")
	}
	if err := checkCoverage(m.Receipt); err != nil {
		return Member{}, err
	}
	if memberDigest(id, key, h.device, h.receipt, h.prompt) != h.digest {
		return Member{}, integrityError("member_integrity_mismatch")
	}
	if err := verifyCoverageIndex(&m.Receipt, h.coverage); err != nil {
		return Member{}, err
	}
	m.Capture.Host, m.Capture.DeviceKey = m.Device.Mgmt, key
	return m, nil
}

// A nil selection is a private pinned replay. Current reads always pass
// a selection, even when they ask for every command.
type memberSelection struct {
	dims     []evidence.Dimension
	commands []string
	ids      []string
}

func (s *memberSelection) resolve(r cache.Receipt) ([]evidence.Dimension, []string, error) {
	if s == nil {
		return nil, nil, nil
	}
	if r.IdentityConflict() {
		return nil, nil, failure.New(failure.CodeDrifted, "current replay").Because("identity_mismatch")
	}
	return s.dims, s.commands, nil
}

const (
	outputColumns = `SELECT o.observation_id,o.status,o.sequence,o.command_sha256,o.observed_at,o.body_sha256,o.bytes,p.command,p.prompt,p.prompt_before,p.prompt_after,p.duration_ns,p.failure,`
	outputTables  = ` FROM observations o LEFT JOIN private_outputs p USING(observation_id) LEFT JOIN bodies b ON b.digest=p.digest`
	outputMember  = ` WHERE o.collection_id=? AND o.device_key=? ORDER BY o.sequence`
	outputQuery   = outputColumns + "b.body" + outputTables + ` AND (?=0 OR p.command IN (SELECT value FROM json_each(?)))` + outputMember
)

func loadMemberFor(ctx context.Context, db historyReader, id, key string, selection *memberSelection) (VerifiedMember, error) {
	m, err := readMemberHeader(ctx, db, id, key)
	if err != nil {
		return VerifiedMember{}, err
	}
	var v VerifiedMember
	// Verify the full receipt and physical order from metadata, but fetch
	// body BLOBs only for requested commands. Never report unchecked bodies.
	dims, commands, err := selection.resolve(m.Receipt)
	if err != nil {
		return v, err
	}
	scoped := len(commands) > 0 || len(dims) > 0
	if len(commands) == 0 && len(dims) > 0 {
		commands = dimensionCommands(m.Receipt, dims)
	}
	names, err := json.Marshal(commands)
	if err != nil {
		return v, err
	}
	rows, err := db.QueryContext(ctx, outputQuery, scoped, string(names), id, key)
	if err != nil {
		return v, fmt.Errorf("environment: replay commands: %w", err)
	}
	return verifyOutputs(rows, id, key, m, selection, dims, commands)
}

func verifyOutputs(rows *sql.Rows, id, key string, m Member, selection *memberSelection, dims []evidence.Dimension, commands []string) (VerifiedMember, error) {
	var v VerifiedMember
	scoped := len(commands) > 0 || len(dims) > 0
	defer rows.Close()
	// Dimensions can share physical commands or include unavailable ones.
	// Use only a bounded capacity hint, never a source of truth for row count.
	count := 0
	for _, d := range m.Receipt.Dimensions {
		count = min(64, count+len(d.Commands))
	}
	raw := make([]cache.CommandReceipt, 0, count)
	var positions []int
	for rows.Next() {
		var cmd cache.CommandReceipt
		o, err := loadOutput(rows, id, key, len(raw), scoped, commands, &cmd)
		if err != nil {
			return v, err
		}
		if !scoped || slices.Contains(commands, o.Command) {
			if scoped {
				positions = append(positions, len(raw))
			} else if len(raw) == 0 {
				m.Capture.Outputs = slices.Grow(m.Capture.Outputs, count)
			}
			m.Capture.Outputs = append(m.Capture.Outputs, o)
		}
		raw = append(raw, cmd)
	}
	if err := rows.Err(); err != nil {
		return v, err
	}
	aligned, err := cache.AlignCommands(m.Receipt, raw)
	if err != nil {
		return v, integrityError("command_receipt_mismatch")
	}
	for _, proof := range aligned.Proofs {
		if proof.Digest == "" {
			return v, ErrUnattestedCommand
		}
	}
	proofs := aligned.Proofs
	if scoped {
		proofs = make([]cache.CommandReceipt, len(positions))
	}
	if selection != nil {
		selection.ids = make([]string, len(proofs))
	}
	for i := range proofs {
		pos := i
		if scoped {
			pos = positions[i]
			proofs[i] = aligned.Proofs[pos]
		}
		if selection != nil {
			selection.ids[i] = ObservationID(id, key, pos)
		}
		proof := proofs[i]
		m.Capture.Outputs[i].CollectionID = proof.CollectionID
		m.Capture.Outputs[i].Identity = proof.Identity
	}
	if scoped {
		scopeReceipt(&m.Receipt, dims, commands)
	}
	return VerifiedMember{Member: m, Proofs: proofs}, nil
}

func dimensionCommands(r cache.Receipt, dims []evidence.Dimension) []string {
	var commands []string
	for _, d := range r.Dimensions {
		if !slices.Contains(dims, d.Dimension) {
			continue
		}
		for _, p := range d.Commands {
			commands = append(commands, p.Command)
		}
	}
	return commands
}

// Keep the original dimension status when all its commands are present.
// A subset cannot certify that an entire multi-command dimension is complete.
func scopeReceipt(r *cache.Receipt, requested []evidence.Dimension, commands []string) {
	dims := r.Dimensions[:0]
	for _, d := range r.Dimensions {
		n := len(d.Commands)
		d.Commands = slices.DeleteFunc(d.Commands, func(c cache.CommandReceipt) bool { return !slices.Contains(commands, c.Command) })
		if len(d.Commands) == 0 {
			// A failed acquisition can attest an attempted dimension
			// even though it produced no command output.
			if n == 0 && slices.Contains(requested, d.Dimension) {
				dims = append(dims, d)
			}
			continue
		}
		if len(d.Commands) != n {
			d = cache.SummarizeCommands(d.Dimension, d.Commands)
			if d.Status.Complete() {
				d.Status = evidence.StatusPartial
			}
		}
		dims = append(dims, d)
	}
	r.Dimensions = dims
	r.Identity = cache.ObservationIdentity(dims)
	r.Snapshot = slices.DeleteFunc(r.Snapshot, func(m cache.CommandMerge) bool { return !slices.Contains(commands, m.Command) })
}

func loadOutput(rows *sql.Rows, id, key string, pos int, scoped bool, commands []string, cmd *cache.CommandReceipt) (capture.Output, error) {
	var o capture.Output
	var n, size int
	var observation, status, cmdDigest, digest, at string
	var before, after, body sql.NullString
	if err := rows.Scan(&observation, &status, &n, &cmdDigest, &at, &digest, &size, &o.Command, &o.Prompt, &before, &after, &o.Duration, &o.Failure, &body); err != nil {
		return o, fmt.Errorf("environment: read command: %w", err)
	}
	expected := "complete"
	if !o.OK() {
		expected = "failed"
	}
	if observation != ObservationID(id, key, pos) || status != expected || n != pos || string(evidence.DigestString(o.Command)) != cmdDigest || before.Valid != after.Valid {
		return o, integrityError("observation_integrity_mismatch")
	}
	if !scoped || slices.Contains(commands, o.Command) {
		if !body.Valid {
			return o, integrityError("observation_body_missing")
		}
		o.Raw = body.String
		if size != len(o.Raw) || string(o.Digest()) != digest {
			return o, integrityError("observation_integrity_mismatch")
		}
	}
	if before.Valid {
		o.RecordedPrompts = &capture.Prompts{Before: before.String, After: after.String}
	}
	if at != "" {
		var err error
		o.RecordedAt, err = time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return o, fmt.Errorf("environment: observed timestamp: %w", err)
		}
	}
	*cmd = cache.CommandReceipt{Command: o.Command, Digest: evidence.Digest(digest), ObservedAt: o.RecordedAt, Failure: o.Failure}
	return o, nil
}

// WalkVerified replays a bounded member at a time within a domain indexing
// transaction. Do not hold a row cursor open while invoking visit.
func WalkVerified(ctx context.Context, tx *sql.Tx, module, id string, visit func(VerifiedMember) error) error {
	last := ""
	for {
		var key string
		err := tx.QueryRowContext(ctx, `SELECT device_key FROM members JOIN collections USING(collection_id) WHERE collection_id=? AND module=? AND device_key>? ORDER BY device_key LIMIT 1`, id, module, last).Scan(&key)
		if errors.Is(err, sql.ErrNoRows) {
			if last == "" {
				return ErrReplayUnavailable
			}
			return nil
		}
		if err != nil {
			return err
		}
		member, err := loadMemberFor(ctx, tx, id, key, nil)
		if err != nil {
			return err
		}
		if err := visit(member); err != nil {
			return err
		}
		last = key
	}
}
