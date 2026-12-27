package ops

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/lease"
	"github.com/gatework/netops/v2/rollout"
	"github.com/gatework/netops/v2/secret"
)

// RollbackMethod names the exact operation submitted for approval.
type RollbackMethod string

// Restoration methods. No fallback is performed.
const (
	RestoreScript     RollbackMethod = "script"
	RestoreCheckpoint RollbackMethod = "checkpoint"
)

// RollbackPlan binds a recovery to one original receipt and observed state.
// It is independent of the original plan's approval.
type RollbackPlan[C any] struct {
	original         *change.Plan[C]
	meta             change.Meta
	baseline, digest evidence.Digest
	commands         []change.Command
	checkpoint       string
}

var recoveryID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// NewRollback prepares a reviewable recovery from a durable receipt. Only
// a verified readback establishes the starting state for this operation.
func NewRollback[C any](meta change.Meta, p *change.Plan[C], rec apply.Record, method RollbackMethod) (*RollbackPlan[C], error) {
	if p == nil || p.Inverted() || meta.ID == p.Meta().ID || !recoveryID.MatchString(meta.ID) || meta.Created.IsZero() || meta.Author == "" || strings.TrimSpace(meta.Author) != meta.Author {
		return nil, apply.ErrProtocol
	}
	digest, err := p.Digest()
	if err != nil {
		return nil, err
	}
	id, d := rec.Identity, p.Target()
	if rec.Schema != apply.SchemaVersion || rec.Mode != apply.ModeExecute || rec.Unconfirmed || !rec.Observed.Valid() || rec.Finished.IsZero() ||
		rec.Started.IsZero() || rec.Finished.Before(rec.Started) || meta.Created.Before(rec.Finished) ||
		(rec.Status != apply.StatusVerified && rec.Status != apply.StatusUncertain) || rec.Pending != nil || rec.Acked != len(p.Commands()) ||
		id.Attempt == "" || id.PlanDigest != digest || id.PlanID != p.Meta().ID || id.Baseline != p.Baseline() ||
		id.Device.ID != d.ID || id.Device.Mgmt != d.Mgmt || id.Device.Platform != d.Platform || id.Device.Labels["view"] != d.Labels["view"] {
		return nil, apply.ErrProtocol
	}
	r := &RollbackPlan[C]{original: p, meta: meta, baseline: rec.Observed}
	switch method {
	case RestoreScript:
		inverse, err := p.Inverse(meta, rec.Observed)
		if err != nil {
			return nil, err
		}
		r.commands = inverse.Commands()
	case RestoreCheckpoint:
		for _, step := range rec.Steps {
			if step.Stage == apply.StageCheckpoint && step.Acked {
				if r.checkpoint != "" || !recoveryID.MatchString(step.Name) {
					return nil, apply.ErrProtocol
				}
				r.checkpoint = step.Name
			}
		}
		if r.checkpoint == "" {
			return nil, change.ErrNoRollback
		}
	default:
		return nil, apply.ErrProtocol
	}
	body, err := json.Marshal(struct {
		Meta    change.Meta
		Receipt apply.Record
		Method  RollbackMethod
	}{meta, rec, method})
	if err != nil {
		return nil, apply.ErrProtocol
	}
	r.digest = evidence.NewHasher("netops/rollback/v1").String("review", string(body)).Sum()
	return r, nil
}

// Meta returns the independent review metadata.
func (p *RollbackPlan[C]) Meta() change.Meta { return p.meta }

// Target returns the original device identity.
func (p *RollbackPlan[C]) Target() device.Device { return p.original.Target() }

// Digest identifies the review and original execution to approve.
func (p *RollbackPlan[C]) Digest() (evidence.Digest, error) { return p.digest, nil }

// Baseline is the observed fingerprint after the original execution.
func (p *RollbackPlan[C]) Baseline() evidence.Digest { return p.baseline }

// Commands returns the reviewed inverse script, empty for native restoration.
func (p *RollbackPlan[C]) Commands() []change.Command { return slices.Clone(p.commands) }

// Checkpoint returns the exact checkpoint selected for recovery.
func (p *RollbackPlan[C]) Checkpoint() string { return p.checkpoint }

// Only the gated execution path exposes a recovery as an apply.Plan.
type approvedRollback[C any] struct{ *RollbackPlan[C] }

func (p approvedRollback[C]) RestoreCheckpoint() string { return p.checkpoint }

// Precheck permits only the exact observed state or an already restored device.
func (p approvedRollback[C]) Precheck(before C) (change.Readiness, error) {
	switch p.original.Fingerprint(before) {
	case p.original.Baseline():
		return change.Satisfied, nil
	case p.baseline:
		return change.Ready, nil
	default:
		return 0, change.ErrDrifted
	}
}

// Verify requires the original baseline.
func (p approvedRollback[C]) Verify(_, after C) (evidence.Digest, error) {
	if !p.original.AtBaseline(after) {
		return "", change.ErrUnverified
	}
	return p.original.Baseline(), nil
}

// RollbackRequest requires fresh rollback authorization and an independent
// approval. Read receives the original plan to identify the model to read.
type RollbackRequest[C any] struct {
	Plan       *RollbackPlan[C]
	Governance Governance
	Authorize  func(device.Device) error
	// Reauthorize optionally rechecks a revocable grant before each operation.
	Reauthorize func(device.Device) error
	Leases      *lease.Manager
	Holder      lease.Holder
	LeaseTTL    time.Duration
	Dialer      Dialer
	Read        func(ctx context.Context, s Session, p *change.Plan[C]) (C, error)
	Journal     apply.Journal
	Mode        apply.Mode
	Redact      secret.Redactor
	Now         func() time.Time
	Notify      Notify
}

// Rollback executes one independently approved restoration, under a new lease.
func Rollback[C any](ctx context.Context, r RollbackRequest[C]) (apply.Record, error) {
	p := r.Plan
	if p == nil || p.original == nil || r.LeaseTTL < 0 || r.Authorize == nil || r.Leases == nil || r.Dialer == nil || r.Read == nil || r.Journal == nil ||
		(r.Mode != apply.ModeExecute && r.Mode != apply.ModeDryRun) {
		return apply.Record{}, apply.ErrProtocol
	}
	g := r.Governance.clone()
	if err := r.Authorize(p.Target()); err != nil {
		return apply.Record{}, ErrUnauthorized
	}
	req, policy := g.Request, g.Policy
	if (req.Author != "" && req.Author != p.meta.Author) || (p.meta.Ticket != "" && req.Ticket != p.meta.Ticket) {
		return apply.Record{}, ErrDenied
	}
	req.Plan, req.Devices, req.Author, req.Now = p.digest, 1, p.meta.Author, clock(r.Now)()
	if slices.ContainsFunc(req.Approvals, func(a governance.Approval) bool { return a.At.Before(p.meta.Created) }) {
		return apply.Record{}, ErrDenied
	}
	if policy.Approvals[req.Class] < 0 {
		return apply.Record{}, ErrDenied
	}
	if policy.Approvals == nil {
		policy.Approvals = map[governance.Class]int{}
	}
	policy.Approvals[req.Class] = max(1, policy.Approvals[req.Class])
	if !governance.Gate(policy, req).Allowed {
		return apply.Record{}, ErrDenied
	}
	deployment := DeployRequest[C]{rollback: p, Leases: r.Leases, Holder: r.Holder, LeaseTTL: r.LeaseTTL, Dialer: r.Dialer, Reauthorize: r.Reauthorize,
		Read: r.Read, Journal: func(*change.Plan[C]) apply.Journal { return r.Journal }, Mode: r.Mode, Redact: r.Redact, Now: r.Now, Notify: r.Notify}
	deployment.prepareLeases(p.digest)
	d := p.Target()
	report, err := deployment.run(ctx, DeployReport{}, []rollout.Wave{{Index: 1, Devices: []device.Device{d}}}, map[string]*change.Plan[C]{d.ID: p.original})
	if len(report.Waves) == 0 || len(report.Waves[0].Outcomes) == 0 {
		return apply.Record{}, err
	}
	o := report.Waves[0].Outcomes[0]
	if o.err == nil && !o.Record.Status.Success() {
		o.err = failure.New(primary(o), "ops: rollback")
	}
	return o.Record, errors.Join(o.err, err)
}
