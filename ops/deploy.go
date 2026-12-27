package ops

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gatework/netops/v2/apply"
	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/batch"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/event"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/health"
	"github.com/gatework/netops/v2/lease"
	"github.com/gatework/netops/v2/rollout"
	"github.com/gatework/netops/v2/secret"
)

// Governance is the change-control check of a deployment.
type Governance struct {
	Policy  governance.Policy
	Request governance.Request // Plan is filled with the change-set digest
}

func (g Governance) clone() Governance {
	g.Request.Approvals = slices.Clone(g.Request.Approvals)
	g.Policy.Approvals = maps.Clone(g.Policy.Approvals)
	g.Policy.MaxDevices = maps.Clone(g.Policy.MaxDevices)
	g.Policy.Windows = slices.Clone(g.Policy.Windows)
	g.Policy.Freezes = slices.Clone(g.Policy.Freezes)
	return g
}

// DeployRequest executes plans across a fleet.
type DeployRequest[C any] struct {
	Plans  []*change.Plan[C]
	Dialer Dialer
	// Read reads the model a plan is checked against, in the open session.
	Read func(ctx context.Context, s Session, p *change.Plan[C]) (C, error)
	// Journal returns the execution journal of a plan on its device.
	Journal func(p *change.Plan[C]) apply.Journal
	// Health, when set, snapshots operational state before and after the
	// change in the same session; Policy gates on it.
	Health       func(ctx context.Context, s Session, d device.Device) (health.Snapshot, error)
	HealthPolicy health.Policy
	// Governance is mandatory for execution and is checked before each wave.
	Governance *Governance
	Strategy   rollout.Strategy
	// Waves, when set, is a reviewed schedule used instead of scheduling
	// with Strategy (whose failure budget still applies). It must name every
	// plan's device exactly once.
	Waves []rollout.Wave
	Mode  apply.Mode
	// Checkpoint takes a platform checkpoint after live preflight.
	// A restoration is a separate, independently approved operation.
	Checkpoint bool
	rollback   *RollbackPlan[C]
	// Save persists the configuration after a verified, healthy change.
	Save bool
	// SaveProcedures freezes one reviewed procedure digest per target ID when
	// Save is set. Use DeployRequest.ChangeSet to issue approvals.
	SaveProcedures map[string]evidence.Digest
	Redact         secret.Redactor
	Events         batch.Events[Outcome]
	// Authorize is mandatory for execution. One refusal before the first
	// wave refuses the whole change set.
	Authorize func(device.Device) error
	// Reauthorize is an optional live grant check. Pass Authorize here as
	// well for revocable grants. Different targets may call it concurrently.
	// A refusal stops this device and counts against the wave failure budget.
	Reauthorize func(device.Device) error
	// Leases is mandatory for execution. It leases each wave's devices (by lease.Key, the
	// management address) before any session opens
	// and releases them after the wave, so other tools cannot change them
	// meanwhile. A conflict fails the wave's devices with session_busy.
	Leases *lease.Manager
	// Holder names the caller. Every invocation adds its own nonce to Purpose.
	Holder lease.Holder
	// LeaseTTL bounds a lease if the process dies; zero means one hour.
	LeaseTTL time.Duration
	// Notify publishes change.executed, change.failed, change.uncertain,
	// change.rolled_back and lease.conflict.
	Notify Notify
	Now    func() time.Time
}

// Outcome is the result of one device.
type Outcome struct {
	err         error
	Device      device.Device    `json:"device"`
	Plan        string           `json:"plan"`
	Record      apply.Record     `json:"record"`
	Health      *health.Decision `json:"health,omitempty"`
	Checkpoint  string           `json:"checkpoint,omitempty"`
	RolledBack  bool             `json:"rolled_back,omitempty"`
	SaveReceipt *SaveReceipt     `json:"save_receipt,omitempty"`
	Saved       bool             `json:"saved,omitempty"`
	// Codes classify failures outside apply: health, checkpoint, rollback,
	// save.
	Codes []failure.Code `json:"codes,omitempty"`
}

func cloneOutcome(o Outcome) Outcome {
	o.Device = o.Device.Clone()
	o.Record = o.Record.Clone()
	if o.SaveReceipt != nil {
		receipt := *o.SaveReceipt
		o.SaveReceipt = &receipt
	}
	o.Codes = slices.Clone(o.Codes)
	if o.Health != nil {
		h := *o.Health
		h.Unverified = slices.Clone(h.Unverified)
		h.Regressions = slices.Clone(h.Regressions)
		o.Health = &h
	}
	return o
}

// Succeeded reports whether the device ended healthy in the intended
// state (or, in a dry run, ready).
func (o Outcome) Succeeded() bool {
	return !o.Record.Unconfirmed && o.Record.Status.Success() && len(o.Codes) == 0 && (o.Health == nil || o.Health.Pass)
}

// WaveReport is the outcomes of one wave.
type WaveReport struct {
	Wave     rollout.Wave `json:"wave"`
	Outcomes []Outcome    `json:"outcomes"`
}

// DeployReport is the result of a deployment.
type DeployReport struct {
	ChangeSet evidence.Digest      `json:"change_set"`
	Gate      *governance.Decision `json:"gate,omitempty"`
	Waves     []WaveReport         `json:"waves"`
	// Pending lists devices not attempted because the rollout stopped.
	Pending []device.Device `json:"pending,omitempty"`
	// Denied lists the authorization refusals that stopped the change set.
	Denied      []string `json:"denied,omitempty"`
	Stopped     bool     `json:"stopped"`
	Interrupted bool     `json:"interrupted"`
}

// Succeeded reports whether every device succeeded.
func (r DeployReport) Succeeded() bool {
	if len(r.Waves) == 0 || r.Stopped || r.Interrupted || len(r.Pending) > 0 || len(r.Denied) > 0 || (r.Gate != nil && !r.Gate.Allowed) {
		return false
	}
	for _, w := range r.Waves {
		if len(w.Outcomes) == 0 || len(w.Outcomes) != len(w.Wave.Devices) || slices.ContainsFunc(w.Outcomes, func(o Outcome) bool { return !o.Succeeded() }) {
			return false
		}
	}
	return true
}

// ErrDenied reports a change set refused by governance.
var ErrDenied = errors.New("ops: change denied by governance")

// ErrUnauthorized reports a change set touching a device the actor may
// not change.
var ErrUnauthorized = errors.New("ops: change not authorized")

// ChangeSet identifies a set of plans without saving. For a deployment with
// persistence, use DeployRequest.ChangeSet to bind the reviewed procedures.
func ChangeSet[C any](plans []*change.Plan[C]) (evidence.Digest, error) {
	digests := make([]evidence.Digest, len(plans))
	for i, p := range plans {
		if p == nil {
			return "", apply.ErrProtocol
		}
		d, err := p.Digest()
		if err != nil {
			return "", err
		}
		digests[i] = d
	}
	return change.SetDigest(digests)
}

// Deploy checks governance, schedules the plans into waves and executes
// each wave, stopping by the strategy's failure budget. Each device is
// handled in a single session: health before, checkpoint, apply, health
// after and gate, then optional save. A failed gate always stops the rollout.
func Deploy[C any](ctx context.Context, r DeployRequest[C]) (DeployReport, error) {
	if err := r.validate(); err != nil {
		return DeployReport{}, err
	}
	// A callback may retain and mutate its own request. Keep the approved
	// plans and reviewed device order independent of those slices.
	r.freeze()
	byID := make(map[string]*change.Plan[C], len(r.Plans))
	targets := make([]device.Device, 0, len(r.Plans))
	for _, p := range r.Plans {
		if p == nil || p.Inverted() {
			return DeployReport{}, fmt.Errorf("%w: nil or inverse plan", apply.ErrProtocol)
		}
		t := p.Target()
		if byID[t.ID] != nil {
			return DeployReport{}, fmt.Errorf("ops: deploy: two plans for %s", t.ID)
		}
		byID[t.ID] = p
		targets = append(targets, t)
	}
	set, err := r.ChangeSet()
	if err != nil {
		return DeployReport{}, fmt.Errorf("ops: deploy: %w", err)
	}
	rep := DeployReport{ChangeSet: set}
	if r.Authorize != nil {
		for _, t := range targets {
			if err := r.Authorize(t.Clone()); err != nil {
				rep.Denied = append(rep.Denied, t.ID)
			}
		}
		if len(rep.Denied) > 0 {
			return rep, ErrUnauthorized
		}
	}
	if r.Governance != nil {
		d := r.approve(set)
		rep.Gate = &d
		if !d.Allowed {
			return rep, ErrDenied
		}
		// Bind the validated identity once. Rechecking time-sensitive
		// gates between waves need not traverse the entire fleet again.
		req := &r.Governance.Request
		req.Plan, req.Author, req.Devices = set, r.Plans[0].Meta().Author, len(r.Plans)
	}
	waves := r.Waves
	if len(waves) == 0 {
		if waves, err = rollout.Schedule(targets, r.Strategy); err != nil {
			return rep, fmt.Errorf("ops: deploy: %w", err)
		}
	}
	if r.Strategy.MaxFailures < 0 {
		return rep, rollout.ErrInvalid
	}
	if err := scheduled(waves, byID); err != nil {
		return rep, err
	}
	if err := r.validateAffinity(byID); err != nil {
		return rep, err
	}
	r.prepareLeases(set)
	return r.run(ctx, rep, waves, byID)
}

func (r *DeployRequest[C]) freeze() {
	r.Plans = slices.Clone(r.Plans)
	r.SaveProcedures = maps.Clone(r.SaveProcedures)
	r.Waves = cloneWaves(r.Waves)
	r.Strategy.Tiers = slices.Clone(r.Strategy.Tiers)
	if r.Governance != nil {
		g := r.Governance.clone()
		r.Governance = &g
	}
	r.HealthPolicy.Dimensions = slices.Clone(r.HealthPolicy.Dimensions)
	r.HealthPolicy.Healthy = maps.Clone(r.HealthPolicy.Healthy)
	for dim, states := range r.HealthPolicy.Healthy {
		r.HealthPolicy.Healthy[dim] = slices.Clone(states)
	}
}

// A reviewed wave may add scheduling labels, but it cannot remove
// anti-affinity constraints from the targets frozen in the plans.
func (r DeployRequest[C]) validateAffinity(byID map[string]*change.Plan[C]) error {
	if len(r.Waves) == 0 {
		return nil // Schedule already validated the generated waves.
	}
	affinity := r.Strategy.AntiAffinity
	if err := rollout.Validate(r.Waves, affinity); err != nil || affinity == nil {
		return err
	}
	return rollout.Validate(r.Waves, func(d device.Device) string {
		return affinity(byID[d.ID].Target())
	})
}

func (r DeployRequest[C]) validate() error {
	if r.Mode != apply.ModeExecute && r.Mode != apply.ModeDryRun {
		return fmt.Errorf("%w: deployment mode %q", apply.ErrProtocol, r.Mode)
	}
	if r.Mode == apply.ModeExecute {
		switch {
		case r.Authorize == nil:
			return failure.Wrap(failure.CodeInvalid, "ops: deploy", apply.ErrProtocol).Because("missing_authorization")
		case r.Leases == nil:
			return failure.Wrap(failure.CodeInvalid, "ops: deploy", apply.ErrProtocol).Because("missing_leases")
		case r.Governance == nil:
			return failure.Wrap(failure.CodeInvalid, "ops: deploy", apply.ErrProtocol).Because("missing_governance")
		}
	}
	if r.LeaseTTL < 0 || r.HealthPolicy.Tolerance < 0 {
		return apply.ErrProtocol
	}
	if r.Health == nil && len(r.HealthPolicy.Dimensions) > 0 {
		return fmt.Errorf("%w: missing health reader", apply.ErrProtocol)
	}
	if len(r.Plans) == 0 || r.Dialer == nil || r.Read == nil || r.Journal == nil {
		return fmt.Errorf("ops: deploy: missing dependency")
	}
	return nil
}

// waveTask keeps the journal opened for this attempt until the renewer
// has exited. A journal factory may return a new attempt on every call.
type waveTask[C any] struct {
	plan    *change.Plan[C]
	journal apply.Journal
}

func (r DeployRequest[C]) runTasks(ctx context.Context, w rollout.Wave, leased *lease.Set, deadline time.Time, byID map[string]*change.Plan[C]) ([]batch.Result[Outcome], error) {
	work, finish := r.guardLeases(ctx, leased, deadline)
	tasks := make(map[string]*waveTask[C], len(w.Devices))
	for _, d := range w.Devices {
		tasks[d.ID] = &waveTask[C]{plan: byID[d.ID]}
	}
	res, err := batch.Run(work, w.Devices, batch.Options[Outcome]{
		Workers: len(w.Devices), Events: r.Events, Now: r.Now, CloneValue: cloneOutcome,
		Task: func(ctx context.Context, d device.Device) (Outcome, error) {
			task := tasks[d.ID]
			task.journal = r.Journal(task.plan)
			o := r.device(ctx, task.plan, task.journal)
			if !o.Succeeded() {
				return o, failure.New(primary(o), "ops: deploy")
			}
			return o, nil
		},
	})
	if lost := finish(); lost != nil {
		err = errors.Join(lost, err, recordLeaseLoss(ctx, res.Results, tasks))
	}
	return res.Results, err
}

func (r DeployRequest[C]) run(ctx context.Context, rep DeployReport, waves []rollout.Wave, byID map[string]*change.Plan[C]) (DeployReport, error) {
	pending, stopped, err := RunWaves(ctx, waves, r.Strategy, func(ctx context.Context, w rollout.Wave) (int, error) {
		if g := r.Governance; g != nil {
			req := g.Request
			req.Now = clock(r.Now)()
			decision := governance.Gate(g.Policy, req)
			rep.Gate = &decision
			if !decision.Allowed {
				rep.Pending = append(rep.Pending, w.Devices...)
				return 0, ErrDenied
			}
		}
		deadline := time.Now().Add(r.LeaseTTL)
		leased, held, leaseErr := r.lease(ctx, w, byID)
		if held != nil {
			rep.Waves = append(rep.Waves, *held)
			return len(held.Outcomes), leaseErr
		}
		results, err := r.runTasks(ctx, w, &leased, deadline, byID)
		wr := WaveReport{Wave: w}
		failed := 0
		for _, x := range results {
			if x.State == batch.StateSkipped {
				rep.Pending = append(rep.Pending, x.Device)
				continue
			}
			wr.Outcomes = append(wr.Outcomes, x.Value)
			if x.Value.Record.Stage == apply.StageHealth {
				err = errors.Join(err, ErrHealth)
			}
			if !x.Value.Succeeded() {
				failed++
			}
		}
		if r.Leases != nil {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), apply.DefaultPersistTimeout)
			releaseErr := r.Leases.Release(releaseCtx, leased)
			cancel()
			if releaseErr != nil {
				err = errors.Join(err, failure.Wrap(failure.CodeStorage, "ops: release wave leases", releaseErr))
			}
		}
		r.announce(ctx, wr.Outcomes)
		rep.Waves = append(rep.Waves, wr)
		return failed, err
	})
	for _, w := range pending {
		rep.Pending = append(rep.Pending, w.Devices...)
	}
	rep.Stopped = stopped
	rep.Interrupted = ctx.Err() != nil
	return rep, err
}

func primary(o Outcome) failure.Code {
	switch {
	case o.Record.Failure != failure.CodeUnset:
		return o.Record.Failure
	case len(o.Codes) > 0:
		return o.Codes[0]
	case o.Health != nil && !o.Health.Pass:
		return failure.CodeUnconfirmed
	}
	return failure.CodeInternal
}

// ErrHealth stops the rollout regardless of the failure budget.
var ErrHealth = errors.New("ops: health gate failed")

func (r DeployRequest[C]) approve(set evidence.Digest) governance.Decision {
	req := r.Governance.Request
	req.Plan, req.Devices, req.Now = set, len(r.Plans), clock(r.Now)()
	author := r.Plans[0].Meta().Author
	if req.Author != "" && req.Author != author {
		return governance.Decision{Refusals: []governance.Reason{governance.ReasonInvalidAuthor}}
	}
	var created time.Time
	for _, p := range r.Plans {
		meta := p.Meta()
		if meta.Author != author {
			return governance.Decision{Refusals: []governance.Reason{governance.ReasonInvalidAuthor}}
		}
		if meta.Ticket != "" && meta.Ticket != req.Ticket {
			return governance.Decision{Refusals: []governance.Reason{governance.ReasonTicketMismatch}}
		}
		if meta.Created.After(created) {
			created = meta.Created
		}
	}
	for _, a := range req.Approvals {
		if a.At.Before(created) {
			return governance.Decision{Refusals: []governance.Reason{governance.ReasonApprovalPredatesPlan}}
		}
	}
	req.Author = author
	return governance.Gate(r.Governance.Policy, req)
}

// device persists the planned receipt before even opening the device.
func (r DeployRequest[C]) device(ctx context.Context, p *change.Plan[C], journal apply.Journal) Outcome {
	var plan apply.Plan[C] = p
	req := apply.Request[C]{Journal: journal, Mode: r.Mode, Redact: r.Redact, Now: r.Now, Reauthorize: r.Reauthorize}
	if r.rollback != nil {
		plan = approvedRollback[C]{r.rollback}
	}
	req.Plan = plan
	d := plan.Target()
	o := Outcome{Device: d, Plan: plan.Meta().ID}
	if r.Checkpoint {
		req.Checkpoint = "netops_" + rand.Text()
	}
	a, err := apply.Begin(ctx, req)
	if err != nil {
		o.err = err
		code := failure.Primary(err)
		digest, _ := plan.Digest()
		now := clock(r.Now)().UTC()
		o.Record = apply.Record{Schema: apply.SchemaVersion, Identity: apply.Identity{Device: d, PlanID: o.Plan, PlanDigest: digest, Baseline: plan.Baseline()}, Mode: r.Mode, Started: now, Finished: now, Status: apply.StatusFailed, Failure: code, Stage: apply.StageJournal, Unconfirmed: true}
		o.Codes = []failure.Code{code}
		return o
	}
	stage := apply.StageOpen
	opErr := ctx.Err()
	var closeErr error
	if opErr == nil {
		opErr, closeErr = r.Dialer.Open(ctx, d.Clone(), func(ctx context.Context, s Session) error {
			var sessionErr error
			stage, sessionErr = r.session(ctx, s, p, a, req, &o)
			return sessionErr
		})
	}
	o.Record, o.err = a.Finalize(ctx, stage, opErr, closeErr)
	if o.Record.SaveReceipt != nil {
		receipt := *o.Record.SaveReceipt
		o.SaveReceipt = &receipt
	}
	o.Codes = failure.Classify(o.err)
	for _, step := range o.Record.Steps {
		if step.Stage == apply.StageCheckpoint && step.Acked {
			o.Checkpoint = step.Name
		}
		if step.Stage == apply.StageSave && step.Acked {
			o.Saved = true
		}
	}
	o.RolledBack = r.rollback != nil && o.Record.Status == apply.StatusVerified && !o.Record.Unconfirmed
	return o
}

func (r DeployRequest[C]) session(ctx context.Context, s Session, p *change.Plan[C], a *apply.Attempt[C], req apply.Request[C], o *Outcome) (apply.Stage, error) {
	d := p.Target()
	var before health.Snapshot
	if r.Health != nil {
		var err error
		before, err = r.Health(ctx, s, d.Clone())
		if err != nil {
			return apply.StageHealth, err
		}
		if gate := health.Gate(before, before, r.HealthPolicy); !gate.Pass {
			o.Health = &gate
			return apply.StageHealth, failure.Wrap(failure.CodeIncomplete, "health", ErrHealth)
		}
	}
	if r.rollback != nil && r.rollback.checkpoint != "" && r.Mode == apply.ModeExecute {
		if cp, ok := s.(Checkpointer); !ok || !cp.CanCheckpoint() {
			return apply.StagePrecheck, failure.New(failure.CodeUnsupported, "restore")
		}
	}
	reader := func(ctx context.Context) (C, error) { return r.Read(ctx, s, p) }
	sess := sessionApplier[C]{s: s, read: reader, checkpoint: req.Checkpoint, procedure: r.SaveProcedures[d.ID]}
	rec, err := a.Execute(ctx, sess)
	if err != nil || rec.Status != apply.StatusVerified {
		return rec.Stage, err
	}
	if r.Health != nil {
		after, err := r.Health(ctx, s, d.Clone())
		if err != nil {
			return apply.StageHealth, err
		}
		gate := health.Gate(before, after, r.HealthPolicy)
		o.Health = &gate
		if !gate.Pass {
			return apply.StageHealth, failure.Wrap(failure.CodeUnconfirmed, "health", ErrHealth)
		}
	}
	if r.Save {
		return apply.StageSave, a.SaveWithReceipt(ctx, sess.persist)
	}
	return apply.StageVerify, nil
}

// Preflighter checks all commands and auxiliary operations before any write.
type Preflighter interface {
	Preflight(ctx context.Context, commands []change.Command, checkpoint string, save bool) error
}

type sessionApplier[C any] struct {
	s          Session
	read       func(context.Context) (C, error)
	checkpoint string
	procedure  evidence.Digest
}

func (a sessionApplier[C]) Read(ctx context.Context) (C, error) { return a.read(ctx) }
func (a sessionApplier[C]) Write(ctx context.Context, cmd change.Command) error {
	w, ok := a.s.(Writer)
	if !ok {
		return failure.New(failure.CodeUnsupported, "write")
	}
	return w.Write(ctx, cmd)
}
func (a sessionApplier[C]) PrepareWrites(ctx context.Context, commands []change.Command) error {
	if _, ok := a.s.(Writer); !ok {
		return failure.New(failure.CodeUnsupported, "write")
	}
	if cp, ok := a.s.(Checkpointer); a.checkpoint != "" && (!ok || !cp.CanCheckpoint()) {
		return failure.New(failure.CodeUnsupported, "checkpoint")
	}
	if pf, ok := a.s.(Preflighter); ok {
		if err := pf.Preflight(ctx, commands, a.checkpoint, a.procedure != ""); err != nil {
			return err
		}
	}
	if a.procedure != "" {
		saver, ok := a.s.(ReviewedSaver)
		if !ok {
			return failure.New(failure.CodeUnsupported, "reviewed save")
		}
		return saver.CheckSave(ctx, a.procedure)
	}
	return nil
}
func (a sessionApplier[C]) Checkpoint(ctx context.Context, name string) error {
	cp, ok := a.s.(Checkpointer)
	if !ok || !cp.CanCheckpoint() {
		return failure.New(failure.CodeUnsupported, "checkpoint")
	}
	return cp.Checkpoint(ctx, name)
}
func (a sessionApplier[C]) Rollback(ctx context.Context, name string) error {
	cp, ok := a.s.(Checkpointer)
	if !ok || !cp.CanCheckpoint() {
		return failure.New(failure.CodeUnsupported, "restore")
	}
	return cp.Rollback(ctx, name)
}

func cloneWaves(waves []rollout.Wave) []rollout.Wave {
	out := slices.Clone(waves)
	for i, w := range out {
		out[i].Devices = slices.Clone(w.Devices)
		for j, d := range w.Devices {
			out[i].Devices[j] = d.Clone()
		}
	}
	return out
}

// scheduled also checks that concurrent tasks cannot share a lease key.
func scheduled[C any](waves []rollout.Wave, byID map[string]*change.Plan[C]) error {
	seen := make(map[string]bool, len(byID))
	for _, w := range waves {
		if len(w.Devices) > batch.MaxWorkers {
			return fmt.Errorf("%w: wave %d too large", batch.ErrInvalid, w.Index)
		}
		if len(w.Devices) == 0 {
			return fmt.Errorf("ops: empty wave %d", w.Index)
		}
		keys := make(map[string]bool, len(w.Devices))
		for _, d := range w.Devices {
			if d.Validate() != nil {
				return fmt.Errorf("%w: invalid wave device", batch.ErrInvalid)
			}
			if byID[d.ID] == nil || seen[d.ID] {
				return fmt.Errorf("ops: deploy: wave %d names %s without a plan or twice", w.Index, d.ID)
			}
			target := byID[d.ID].Target()
			if target.Mgmt != d.Mgmt.Unmap() || target.Platform != d.Platform || target.Labels["view"] != d.Labels["view"] {
				return fmt.Errorf("ops: wave %d identity differs from plan for %s", w.Index, d.ID)
			}
			key := lease.Key(d)
			if keys[key] {
				return fmt.Errorf("%w: wave %d repeats management address %s", batch.ErrInvalid, w.Index, key)
			}
			keys[key], seen[d.ID] = true, true
		}
	}
	if len(seen) != len(byID) {
		return fmt.Errorf("ops: deploy: waves leave %d planned devices out", len(byID)-len(seen))
	}
	return nil
}

// lease takes the wave's leases. On a conflict it returns the wave with
// every device failed as busy, and nothing is opened.
func (r DeployRequest[C]) lease(ctx context.Context, w rollout.Wave, byID map[string]*change.Plan[C]) (lease.Set, *WaveReport, error) {
	if r.Leases == nil {
		return lease.Set{}, nil, nil
	}
	ids := make([]string, len(w.Devices))
	for i, d := range w.Devices {
		ids[i] = lease.Key(d)
	}
	set, err := r.Leases.Acquire(ctx, ids, r.Holder, r.LeaseTTL)
	if err == nil {
		return set, nil, nil
	}
	code := failure.CodeStorage
	switch {
	case errors.Is(err, lease.ErrHeld) && !errors.Is(err, lease.ErrCleanup):
		code = failure.CodeBusy
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		code = failure.Primary(err)
	}
	now := clock(r.Now)().UTC()
	wr := &WaveReport{Wave: w}
	for _, d := range w.Devices {
		var p apply.Plan[C] = byID[d.ID]
		if r.rollback != nil {
			p = approvedRollback[C]{r.rollback}
		}
		digest, _ := p.Digest()
		o := Outcome{Device: d, Plan: p.Meta().ID, Codes: []failure.Code{code}, Record: apply.Record{
			Schema: apply.SchemaVersion, Identity: apply.Identity{Device: d, PlanID: p.Meta().ID, PlanDigest: digest, Baseline: p.Baseline()},
			Mode: r.Mode, Status: apply.StatusFailed, Failure: code, Stage: apply.StageLease,
			Started: now, Finished: now,
		}}
		wr.Outcomes = append(wr.Outcomes, o)
	}
	if !errors.Is(err, lease.ErrHeld) {
		return lease.Set{}, wr, failure.Wrap(code, "ops: acquire leases", err)
	}
	summary := "devices of wave " + fmt.Sprint(w.Index) + " are leased by another change"
	target := w.Devices[0]
	var fields []evidence.Field
	if held, ok := errors.AsType[*lease.HeldError](err); ok {
		for _, d := range w.Devices {
			if lease.Key(d) == held.Lease.Device {
				target = d
				break
			}
		}
		summary = held.Lease.Device + " is leased by " + held.Lease.Holder.String()
		fields = event.Fields("holder", held.Lease.Holder.String(), "until", held.Lease.Expires.Format(time.RFC3339))
	}
	r.Notify.emit(ctx, event.KindLeaseConflict, assess.SeverityMedium, now, target, summary, fields...)
	if code != failure.CodeBusy {
		return lease.Set{}, wr, failure.Wrap(code, "ops: acquire leases", err)
	}
	return lease.Set{}, wr, nil
}

// announce publishes the outcome of each device that wrote or tried to.
func (r DeployRequest[C]) announce(ctx context.Context, outcomes []Outcome) {
	for _, o := range outcomes {
		at := o.Record.Finished
		if at.IsZero() {
			at = clock(r.Now)()
		}
		fields := event.Fields("plan", o.Plan, "status", string(o.Record.Status))
		switch {
		case o.Record.Status == apply.StatusUncertain:
			r.Notify.emit(ctx, event.KindChangeUncertain, assess.SeverityCritical, at, o.Device, "change "+o.Plan+" may be partly applied; verify by hand", fields...)
		case o.RolledBack:
			r.Notify.emit(ctx, event.KindChangeRolledBack, assess.SeverityHigh, at, o.Device, "change "+o.Plan+" was restored under a separate approval", fields...)
		case o.Record.Status == apply.StatusFailed:
			r.Notify.emit(ctx, event.KindChangeFailed, assess.SeverityHigh, at, o.Device, "change "+o.Plan+" failed before writing", append(fields, event.Fields("code", string(primary(o)))...)...)
		case o.Record.Status == apply.StatusVerified && o.Succeeded():
			r.Notify.emit(ctx, event.KindChangeExecuted, assess.SeverityInfo, at, o.Device, "change "+o.Plan+" verified", fields...)
		case o.Record.Status == apply.StatusVerified:
			r.Notify.emit(ctx, event.KindChangeFailed, assess.SeverityHigh, at, o.Device, "change "+o.Plan+" verified but failed afterwards", append(fields, event.Fields("code", string(primary(o)))...)...)
		}
	}
}
