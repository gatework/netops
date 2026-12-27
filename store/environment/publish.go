package environment

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"iter"
	"net/netip"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/backup"
)

// NewCollection assigns an independent acquisition ID, including for concurrent live runs.
func NewCollection(module string, started time.Time) Collection {
	return Collection{ID: module + "-" + rand.Text(), Module: module, Started: started}
}

// Publish stores a completed run under the explicitly resolved data root. A
// caller should retain its ID in the operator receipt for later replay.
func Publish(ctx context.Context, root, name string, c Collection) (err error) {
	return withWriter(ctx, root, name, func(db *DB) error { return db.Save(ctx, c) })
}

// PublishStream saves a bounded stream of verified members to one environment.
func PublishStream(ctx context.Context, root, name string, c Collection, members iter.Seq2[Member, error]) error {
	return withWriter(ctx, root, name, func(db *DB) error { return db.SaveStream(ctx, c, members) })
}

func withWriter(ctx context.Context, root, name string, f func(*DB) error) (err error) {
	name = cmp.Or(name, "default")
	path, err := Path(root, name)
	if err != nil {
		return err
	}
	db, err := OpenWriter(ctx, path, name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return f(db)
}

// BackupMembers reopens a completed native configuration batch. PublishBackup
// streams this same verification directly into the transaction for larger fleets.
func BackupMembers(ctx context.Context, dir string) ([]Member, error) {
	var out []Member
	for m, err := range backupMembers(ctx, dir) {
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func backupMembers(ctx context.Context, dir string) iter.Seq2[Member, error] {
	return func(yield func(Member, error) bool) {
		files, err := backup.Open(ctx, dir)
		if err != nil {
			yield(Member{}, err)
			return
		}
		check := files.Verification()
		for _, row := range files.Records() {
			m, err := backupMember(ctx, check, row)
			if !yield(m, err) || err != nil {
				return
			}
		}
	}
}

func backupMember(ctx context.Context, check *backup.Verification, row backup.Record) (Member, error) {
	d := row.Device()
	m := Member{Device: d, Receipt: cache.Receipt{Device: d, Source: cache.SourceUnavailable, Failure: failure.CodeIncomplete}}
	if row.Status == backup.StatusAvailable {
		text, r, err := check.Read(ctx, row.Host)
		if err != nil {
			return Member{}, err
		}
		if r.Status != backup.StatusAvailable || r.Digest == "" || r.TimeBasis != "observation" {
			return Member{}, fmt.Errorf("environment: backup receipt lacks verified observation for %s", d.ID)
		}
		o := capture.Output{Command: "running-config", Raw: text, RecordedAt: r.CapturedAt, Identity: r.SessionIdentity, CollectionID: r.CollectionID}
		if string(o.Digest()) != r.Digest {
			return Member{}, errors.New("environment: configuration receipt digest mismatch")
		}
		m.Capture = capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{o}}
		m.Receipt.Source, m.Receipt.Stored, m.Receipt.Failure = cmp.Or(r.Source, cache.SourceCollected), true, failure.CodeUnset
		cmd := cache.CommandReceipt{Command: o.Command, Source: m.Receipt.Source, ObservedAt: r.CapturedAt, Digest: o.Digest(), Identity: o.Identity, CollectionID: o.CollectionID}
		m.Receipt.Identity = o.Identity
		m.Receipt.Dimensions = []cache.DimensionReceipt{{Dimension: "configuration", Status: evidence.StatusComplete, Source: cmd.Source, ObservedAt: cmd.ObservedAt, Identity: cmd.Identity, Commands: []cache.CommandReceipt{cmd}}}
	} else {
		if code := failure.Code(row.Reason); code.Valid() {
			m.Receipt.Failure = code
		}
		if row.SessionIdentity == cache.IdentityMismatch {
			m.Receipt.Failure = failure.CodeDrifted
		}
		cmd := cache.CommandReceipt{Command: "running-config", Source: cache.SourceUnavailable, Failure: m.Receipt.Failure, Identity: row.SessionIdentity, CollectionID: row.CollectionID}
		dim := cache.SummarizeCommands("configuration", []cache.CommandReceipt{cmd})
		m.Receipt.Identity, m.Receipt.Dimensions = dim.Identity, []cache.DimensionReceipt{dim}
	}
	return m, nil
}

// ReceiptMembers takes only observations explicitly attested by the request.
// A refresh result may also contain older unrelated outputs for the device.
func ReceiptMembers(receipts []cache.Receipt, captures []capture.Capture) ([]Member, error) {
	byHost := make(map[netip.Addr]capture.Capture, len(captures))
	for _, c := range captures {
		if _, ok := byHost[c.Host]; ok {
			return nil, errors.New("environment: duplicate device capture")
		}
		byHost[c.Host] = c
	}
	members := make([]Member, 0, len(receipts))
	for i := range receipts {
		r := &receipts[i]
		m, err := AttestedMember(*r, byHost[r.Device.Mgmt])
		if err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	return members, nil
}

// AttestedMember binds verified command bytes to the receipt's device and time.
func AttestedMember(r cache.Receipt, c capture.Capture) (Member, error) {
	m, _, err := AttestCommands(r, c)
	return m, err
}

// AttestCommands verifies the input capture and returns the proofs in the
// same order as the retained outputs, ready for domain projection.
func AttestCommands(r cache.Receipt, c capture.Capture) (Member, []cache.CommandReceipt, error) {
	m := Member{Device: r.Device.Clone(), Receipt: r.Clone(), Capture: capture.Capture{Host: r.Device.Mgmt, DeviceKey: r.DeviceKey(), Prompt: c.Prompt}}
	proofs, err := matchCommands(r, c)
	if err != nil {
		return Member{}, nil, err
	}
	retained := proofs[:0]
	for i, p := range proofs {
		if p.Digest != "" {
			retained = append(retained, p)
			m.Capture.Outputs = append(m.Capture.Outputs, c.Outputs[i])
		}
	}
	return m, retained, nil
}

// Keep the reason stable. Neither device labels nor command text belong in
// errors returned to an operator or an audit consumer.
func integrityError(reason string) error {
	return failure.New(failure.CodeStorage, "environment").Because(reason)
}

// ErrUnattestedCommand marks an output without a command-level witness.
// Never infer the missing proof from the body being verified.
var ErrUnattestedCommand = errors.New("environment: unattested command")

func checkCoverage(r cache.Receipt) error {
	for _, d := range r.Dimensions {
		if d.Status.Usable() && len(d.Commands) == 0 {
			return ErrUnattestedCommand
		}
	}
	return nil
}

// MatchCommands returns one receipt per output, in capture order. Unlike
// AttestedMember, it rejects any extra bytes not covered by the receipt.
func MatchCommands(r cache.Receipt, c capture.Capture) ([]cache.CommandReceipt, error) {
	proofs, err := matchCommands(r, c)
	if err != nil {
		return nil, err
	}
	for _, p := range proofs {
		if p.Digest == "" {
			return nil, ErrUnattestedCommand
		}
	}
	return proofs, nil
}

// The incoming capture must carry its own session evidence. A receipt alone
// cannot confer an identity on an unbound output at publication time.
func matchCommands(r cache.Receipt, c capture.Capture) ([]cache.CommandReceipt, error) {
	proofs, err := alignCommands(r, c)
	if err != nil {
		return nil, err
	}
	for i, p := range proofs {
		o := c.Outputs[i]
		if p.Digest != "" && (o.CollectionID != p.CollectionID || o.Identity != p.Identity) {
			return nil, integrityError("command_identity_mismatch")
		}
	}
	return proofs, nil
}

// A probe shared by dimensions can have several references. Within one
// procedure each repeated invocation consumes its own output, even when
// the clock and bytes are identical.
func alignCommands(r cache.Receipt, c capture.Capture) ([]cache.CommandReceipt, error) {
	if !c.Empty() && (c.Host != r.Device.Mgmt || c.DeviceKey != "" && c.DeviceKey != r.DeviceKey()) {
		return nil, integrityError("capture_identity_mismatch")
	}
	if err := checkCoverage(r); err != nil {
		return nil, err
	}
	raw := make([]cache.CommandReceipt, len(c.Outputs))
	for i, o := range c.Outputs {
		raw[i] = cache.CommandReceipt{CollectionID: o.CollectionID, Identity: o.Identity, Command: o.Command, Digest: o.Digest(), ObservedAt: o.RecordedAt, Failure: o.Failure}
	}
	a, err := cache.AlignCommands(r, raw)
	if err != nil {
		return nil, integrityError("command_receipt_mismatch")
	}
	return a.Proofs, nil
}

// PublishBackup publishes a finished native-configuration batch and returns its immutable ID.
func PublishBackup(ctx context.Context, dataRoot, name, module, batchDir string, started, finished time.Time) (string, error) {
	if batchDir == "" {
		return "", nil
	}
	c := NewCollection(module, started)
	c.Finished = finished
	if err := PublishStream(ctx, dataRoot, name, c, backupMembers(ctx, batchDir)); err != nil {
		return "", err
	}
	return c.ID, nil
}

// PublishLatest advances the relative link only for the newest committed
// acquisition. Last completion, with collection ID as the tie-breaker, wins.
func PublishLatest(ctx context.Context, path, name, module, id, root, batchDir string) (bool, error) {
	var current bool
	err := store.PublishBatchLinkIf(ctx, root, "latest", batchDir, func() (bool, error) {
		rows, err := ListBatches(ctx, path, CollectionRef{Environment: name, Module: module}, 1)
		if err != nil {
			return false, err
		}
		current = len(rows) == 1 && rows[0].ID == id
		return current, nil
	})
	return current && err == nil, err
}
