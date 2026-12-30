package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"regexp"
	"slices"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
)

// Collection binds observed facts to one acquisition.
type Collection struct {
	configCutoff string
	// CommitHolds protects dependent projections in the initial commit. Holds
	// are mutable retention state, never part of the immutable acquisition
	// digest. Idempotent retries must not resurrect already released holds.
	CommitHolds       []Hold `json:"-"`
	ID, Module        string
	Started, Finished time.Time
	Devices           []Member
	Locations         []Location
	Findings          []Finding
}

// Member preserves selection even when acquisition failed.
type Member struct {
	sample *configSample
	// Index writes private, rebuildable indexes in this member's transaction.
	// It runs only on first publication, after verifying the raw evidence.
	Index      func(context.Context, *sql.Tx, string) error `json:"-"`
	Projection []byte                                       `json:",omitempty"` // Versioned private domain facts, tied to this receipt.
	Device     device.Device
	Capture    capture.Capture
	Receipt    cache.Receipt
	Locations  []Location
	Findings   []Finding
}

// Location is a sourced endpoint claim from a domain projection.
type Location struct {
	DeviceKey, ObservationID, Subject, Kind, Location string
	ObservedAt                                        time.Time

	// Missing scope stays unknown on replay. Legacy zero values never imply a default VRF.
	Region string `json:",omitempty"`
	VRF    string `json:",omitempty"`
	VNI    uint32 `json:",omitempty"`
	VLAN   int    `json:",omitempty"`
}

// Finding records an assessment with its applicability or coverage status.
type Finding struct{ DeviceKey, ObservationID, Rule, Severity, Status string }

// Plan is the public identity of a reviewed change.
type Plan struct {
	ID, Module, Status string
	CreatedAt          time.Time
}

// Attempt records the status observed for one execution.
type Attempt struct {
	ID, Status string
	ObservedAt time.Time
}

func utc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	// Fixed-width UTC makes SQLite binary ordering precise to one nanosecond.
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

// ObservationID is stable for an output's zero-based position within this device's run.
func ObservationID(collection, key string, sequence int) string {
	return evidence.ObservationID(collection, key, sequence)
}

// Save publishes a collection and its evidence together. Retrying the same
// collection is idempotent. A reused ID with different evidence is rejected.
func (s *DB) Save(ctx context.Context, c Collection) error {
	members := slices.Clone(c.Devices)
	for i := range members {
		members[i].sample = prepareConfig(ctx, members[i])
	}
	c.Devices = nil
	return s.savePrepared(ctx, c, func(yield func(Member, error) bool) {
		for _, m := range members {
			if !yield(m, nil) {
				return
			}
		}
	})
}

func (c *Collection) validStream() bool {
	return c.ID != "" && validName.MatchString(c.Module) && (c.Started.IsZero() || c.Finished.IsZero() || !c.Started.After(c.Finished)) && len(c.Devices) == 0
}

func (c *Collection) setConfigCutoff(ctx context.Context, tx *sql.Tx, publish bool) error {
	c.configCutoff = utc(c.Finished)
	if now := utc(time.Now()); publish && c.configCutoff > now {
		c.configCutoff = now
		if err := exec(ctx, tx, "INSERT INTO private_config_cutoff_v2 VALUES(?,?)", c.ID, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *DB) savePrepared(ctx context.Context, c Collection, members iter.Seq2[Member, error]) error {
	if !c.validStream() || members == nil {
		return errors.New("environment: invalid collection")
	}
	header, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("environment: collection metadata: %w", err)
	}
	h := evidence.NewHasher("environment-collection-v1").String("collection", string(header))
	job, _ := ctx.Value(jobKey{}).(*jobHolds)
	err = s.Write(ctx, func(tx *sql.Tx) error {
		var old string
		err := tx.QueryRowContext(ctx, "SELECT digest FROM collection_hash WHERE collection_id=?", c.ID).Scan(&old)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("environment: stored digest: %w", err)
		}
		if old == "" {
			if err := exec(ctx, tx, "INSERT INTO collections VALUES(?,?,?,?)", c.ID, c.Module, utc(c.Started), utc(c.Finished)); err != nil {
				return err
			}
		}
		if err := c.setConfigCutoff(ctx, tx, old == ""); err != nil {
			return err
		}
		if job != nil {
			if err := changeHolds(ctx, tx, []Hold{job.hold(c.ID)}, true); err != nil {
				return err
			}
		}
		if err := consumeMembers(ctx, tx, c, h, old == "", members); err != nil {
			return err
		}
		digest := string(h.Sum())
		if old != "" {
			if old != digest {
				return errors.New("environment: collection identity conflict")
			}
			return nil
		}
		return finalizeCollection(ctx, tx, c, digest)
	})
	if err == nil {
		if job != nil {
			job.committed(s, c.ID)
		}
		evidence.Published(ctx, c.Module, "collection_id", c.ID)
	}
	return err
}

func finalizeCollection(ctx context.Context, tx *sql.Tx, c Collection, digest string) error {
	if len(c.CommitHolds) > 0 {
		if err := changeHolds(ctx, tx, c.CommitHolds, true); err != nil {
			return err
		}
	}
	if err := saveFacts(ctx, tx, c); err != nil {
		return err
	}
	return exec(ctx, tx, "INSERT INTO collection_hash VALUES(?,?)", c.ID, digest)
}

func consumeMembers(ctx context.Context, tx *sql.Tx, c Collection, h *evidence.Hasher, write bool, members iter.Seq2[Member, error]) error {
	for m, err := range members {
		if err != nil {
			return err
		}
		// The transaction publishes this copy only if every member commits.
		m.Receipt.BatchStored = true
		// Validate at this boundary even when a producer already projected the
		// capture. Reuse the verified digests for identity and persistence.
		proofs, err := MatchCommands(m.Receipt, m.Capture)
		if err != nil {
			return err
		}
		if err := hashMember(h, m, proofs); err != nil {
			return err
		}
		if write {
			if err := saveMember(ctx, tx, c, &m, proofs); err != nil {
				return err
			}
			if m.Index != nil {
				if err := m.Index(ctx, tx, c.ID); err != nil {
					return fmt.Errorf("environment: index member: %w", err)
				}
			}
		}
	}
	return nil
}
func hashMember(h *evidence.Hasher, m Member, proofs []cache.CommandReceipt) error {
	body, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("environment: member metadata: %w", err)
	}
	h.String("member", string(body))
	for i, o := range m.Capture.Outputs {
		h.String("body", string(proofs[i].Digest)).Bool("prompts", o.RecordedPrompts != nil)
		if o.RecordedPrompts != nil {
			h.String("before", o.RecordedPrompts.Before).String("after", o.RecordedPrompts.After)
		}
	}
	return nil
}

func exec(ctx context.Context, tx *sql.Tx, stmt string, args ...any) error {
	if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
		return fmt.Errorf("environment: persist record: %w", err)
	}
	return nil
}

func saveMember(ctx context.Context, tx *sql.Tx, c Collection, m *Member, proofs []cache.CommandReceipt) error {
	run := c.ID
	d := m.Device.Normalize()
	if err := d.Validate(); err != nil {
		return err
	}
	key := cache.DeviceKey(d, d.Labels["view"])
	if m.Capture.Host.IsValid() && m.Capture.Host.Unmap() != d.Mgmt || m.Capture.DeviceKey != "" && m.Capture.DeviceKey != key || m.Receipt.DeviceKey() != key {
		return errors.New("environment: device identity mismatch")
	}
	seen := c.Finished
	if seen.IsZero() {
		seen = c.Started
	}
	if err := saveDevice(ctx, tx, key, d, seen); err != nil {
		return err
	}
	if err := exec(ctx, tx, "INSERT INTO members VALUES(?,?,?,?)", run, key, m.Receipt.Source, m.Receipt.Failure); err != nil {
		return err
	}
	for _, dim := range m.Receipt.Dimensions {
		if err := exec(ctx, tx, "INSERT INTO coverage VALUES(?,?,?,?,?,?)", run, key, dim.Dimension, dim.Status, dim.Source, utc(dim.ObservedAt)); err != nil {
			return err
		}
	}
	dev, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("environment: device: %w", err)
	}
	receipt, err := json.Marshal(m.Receipt)
	if err != nil {
		return fmt.Errorf("environment: receipt: %w", err)
	}
	witness := memberDigest(run, key, dev, receipt, m.Capture.Prompt)
	if err = exec(ctx, tx, "INSERT INTO private_members VALUES(?,?,?,?,?,?)", run, key, string(dev), string(receipt), m.Capture.Prompt, witness); err != nil {
		return err
	}
	if len(m.Projection) != 0 {
		if err := saveProjection(ctx, tx, c, key, receipt, m.Projection); err != nil {
			return err
		}
	}
	for i, o := range m.Capture.Outputs {
		if err = saveOutput(ctx, tx, run, key, i, o, proofs[i].Digest); err != nil {
			return err
		}
	}
	if m.sample.eligible(c.configCutoff) {
		if err = m.sample.insert(ctx, tx, key, run); err != nil {
			return err
		}
	}
	return saveFacts(ctx, tx, Collection{ID: run, Locations: m.Locations, Findings: m.Findings})
}

// memberDigest detects incidental corruption of private metadata, including
// provenance claims that cannot be inferred from the raw command bytes.
func memberDigest(run, key string, device, receipt []byte, prompt string) evidence.Digest {
	return evidence.NewHasher("environment-member-v2").
		String("run", run).String("key", key).String("device", string(device)).
		String("receipt", string(receipt)).String("prompt", prompt).Sum()
}

func saveDevice(ctx context.Context, tx *sql.Tx, key string, d device.Device, at time.Time) error {
	stamp := utc(at)
	labels := map[string]string{}
	for name, v := range d.Labels {
		if !sensitiveLabel.MatchString(name) {
			labels[name] = v
		}
	}
	encoded, err := json.Marshal(labels)
	if err != nil {
		return fmt.Errorf("environment: inventory labels: %w", err)
	}
	if err := exec(ctx, tx, `INSERT INTO devices VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(device_key) DO UPDATE SET name=excluded.name,site=excluded.site,role=excluded.role,vendor=excluded.vendor,model=excluded.model,labels=excluded.labels WHERE coalesce((SELECT observed_at FROM device_clock WHERE device_key=excluded.device_key),'')<=?`, key, d.ID, d.Mgmt.String(), d.Platform, d.Labels["view"], d.Name, d.Site, d.Role, d.Vendor, d.Model, string(encoded), stamp); err != nil {
		return err
	}
	return exec(ctx, tx, "INSERT INTO device_clock VALUES(?,?) ON CONFLICT(device_key) DO UPDATE SET observed_at=max(observed_at,excluded.observed_at)", key, stamp)
}

var sensitiveLabel = regexp.MustCompile(`(?i)(password|passwd|secret|credential|token|private[._-]?key|community|api[._-]?key)`)

func saveOutput(ctx context.Context, tx *sql.Tx, run, key string, pos int, o capture.Output, digest evidence.Digest) error {
	if o.Command == "" {
		return errors.New("environment: missing command identity")
	}
	if err := exec(ctx, tx, "INSERT INTO bodies VALUES(?,?) ON CONFLICT(digest) DO NOTHING", digest, []byte(o.Raw)); err != nil {
		return err
	}
	id := ObservationID(run, key, pos)
	status := "complete"
	if !o.OK() {
		status = "failed"
	}
	if err := exec(ctx, tx, "INSERT INTO observations VALUES(?,?,?,?,?,?,?,?,?)", id, run, key, pos, evidence.DigestString(o.Command), utc(o.RecordedAt), status, digest, len(o.Raw)); err != nil {
		return err
	}
	var before, after *string
	if o.RecordedPrompts != nil {
		before = &o.RecordedPrompts.Before
		after = &o.RecordedPrompts.After
	}
	return exec(ctx, tx, "INSERT INTO private_outputs VALUES(?,?,?,?,?,?,?,?)", id, digest, o.Command, o.Prompt, before, after, int64(o.Duration), o.Failure)
}

func saveFacts(ctx context.Context, tx *sql.Tx, c Collection) error {
	for _, r := range c.Locations {
		if r.Region == "" && r.VRF == "" && r.VNI == 0 && r.VLAN == 0 {
			if err := exec(ctx, tx, "INSERT INTO locations VALUES(?,?,nullif(?,''),?,?,?,?)", c.ID, r.DeviceKey, r.ObservationID, r.Subject, r.Kind, r.Location, utc(r.ObservedAt)); err != nil {
				return err
			}
			continue
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO scoped_locations VALUES(NULL,?,?,nullif(?,''),?,?,?,?,nullif(?,''),nullif(?,''),nullif(?,0))", c.ID, r.DeviceKey, r.ObservationID, r.Subject, r.Kind, r.Location, utc(r.ObservedAt), r.Region, r.VRF, r.VNI)
		if err != nil {
			return fmt.Errorf("environment: save scoped location: %w", err)
		}
		if r.VLAN != 0 {
			if err := saveVLAN(ctx, tx, res, r.VLAN); err != nil {
				return err
			}
		}
	}
	for _, r := range c.Findings {
		if err := exec(ctx, tx, "INSERT INTO findings VALUES(?,?,nullif(?,''),?,?,?)", c.ID, r.DeviceKey, r.ObservationID, r.Rule, r.Severity, r.Status); err != nil {
			return err
		}
	}
	return nil
}

func saveVLAN(ctx context.Context, tx *sql.Tx, res sql.Result, vlan any) error {
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("environment: scoped location id: %w", err)
	}
	return exec(ctx, tx, "INSERT INTO location_vlans VALUES(?,?)", id, vlan)
}

// SaveChange retains an immutable plan identity and each execution's latest observed state.
func (s *DB) SaveChange(ctx context.Context, p Plan, a *Attempt) error {
	if p.ID == "" || p.Module == "" || a != nil && a.ID == "" {
		return errors.New("environment: invalid plan or attempt")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		if err := exec(ctx, tx, "INSERT INTO plans VALUES(?,?,?,?) ON CONFLICT(plan_id) DO NOTHING", p.ID, p.Module, p.Status, utc(p.CreatedAt)); err != nil {
			return err
		}
		var existing, at string
		if err := tx.QueryRowContext(ctx, "SELECT module,created_at FROM plans WHERE plan_id=?", p.ID).Scan(&existing, &at); err != nil {
			return fmt.Errorf("environment: plan identity: %w", err)
		}
		if existing != p.Module || at != utc(p.CreatedAt) {
			return errors.New("environment: conflicting plan identity")
		}
		if a == nil {
			return nil
		}
		var owner, oldStatus, oldTime string
		err := tx.QueryRowContext(ctx, "SELECT plan_id,status,observed_at FROM attempts WHERE attempt_id=?", a.ID).Scan(&owner, &oldStatus, &oldTime)
		if errors.Is(err, sql.ErrNoRows) {
			return exec(ctx, tx, "INSERT INTO attempts VALUES(?,?,?,?)", a.ID, p.ID, a.Status, utc(a.ObservedAt))
		}
		if err != nil {
			return fmt.Errorf("environment: read attempt: %w", err)
		}
		if owner != p.ID || oldTime == utc(a.ObservedAt) && oldStatus != a.Status {
			return errors.New("environment: conflicting execution identity")
		}
		previous, _ := time.Parse(time.RFC3339Nano, oldTime)
		if !a.ObservedAt.After(previous) {
			return nil
		}
		return exec(ctx, tx, "UPDATE attempts SET status=?, observed_at=? WHERE attempt_id=?", a.Status, utc(a.ObservedAt), a.ID)
	})
}

// SourceObservation resolves a dimension derived from a single verified command
// to its observation. A composite fact keeps its collection and device as provenance.
func (m *Member) SourceObservation(collection string, refs []evidence.SourceRef) string {
	if len(refs) != 1 {
		return ""
	}
	var id string
	for i, o := range m.Capture.Outputs {
		if o.Command == refs[0].Command && o.Digest() == refs[0].Digest {
			if id != "" || !o.OK() {
				return ""
			}
			id = ObservationID(collection, cache.DeviceKey(m.Device, m.Device.Labels["view"]), i)
		}
	}
	return id
}
