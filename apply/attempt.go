package apply

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

// Attempt owns one durable execution. Copies share the same state.
// Begin precedes opening a session. Execute and Finalize may each run once.
type Attempt[C any] struct{ state *execution[C] }

type execution[C any] struct {
	busy               atomic.Bool
	last               atomic.Pointer[Record]
	req                Request[C]
	rec                Record
	commands           []change.Command
	restore            string
	saveOnly           evidence.Digest
	started, finalized bool
	err                error
}

func validCheckpoint(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, ch := range name {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' || ch == '.') {
			return false
		}
	}
	return name != "." && name != ".."
}

// Begin freezes the command sequence and persists planned. On failure the
// caller must not open a session or contact the device.
func Begin[C any](ctx context.Context, req Request[C]) (*Attempt[C], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if req.Plan == nil || req.Journal == nil || (req.Mode != ModeExecute && req.Mode != ModeDryRun) {
		return nil, ErrProtocol
	}
	if req.Classify == nil {
		req.Classify = failure.Classify
	}
	if req.Now == nil {
		req.Now = time.Now
	}
	if req.PersistTimeout <= 0 {
		req.PersistTimeout = DefaultPersistTimeout
	}
	digest, err := req.Plan.Digest()
	if err != nil {
		return nil, failure.Wrap(failure.CodeProtocol, "apply: digest", errors.Join(ErrProtocol, err))
	}
	if inv, ok := req.Plan.(interface{ Inverted() bool }); ok && inv.Inverted() {
		// An inverse needs a distinct recovery plan, receipt and approval.
		return nil, ErrProtocol
	}
	var restore string
	if cp, ok := req.Plan.(CheckpointPlan); ok {
		restore = cp.RestoreCheckpoint()
	}
	// A save-only plan binds a reviewed device procedure and has no CLI
	// commands. Never treat an ordinary empty script as a persistence request.
	var saveOnly evidence.Digest
	if p, ok := req.Plan.(interface{ SaveProcedure() evidence.Digest }); ok {
		saveOnly = p.SaveProcedure()
	}
	cmds := slices.Clone(req.Plan.Commands())
	if saveOnly != "" && (!saveOnly.Valid() || restore != "" || req.Checkpoint != "" || len(cmds) != 0) {
		return nil, ErrProtocol
	}
	if !digest.Valid() || !req.Plan.Baseline().Valid() || req.Plan.Target().Validate() != nil ||
		(req.Mode == ModeExecute && len(cmds) == 0 && restore == "" && saveOnly == "") ||
		(restore != "" && (len(cmds) != 0 || req.Checkpoint != "")) ||
		(req.Checkpoint != "" && !validCheckpoint(req.Checkpoint)) || (restore != "" && !validCheckpoint(restore)) {
		return nil, ErrProtocol
	}
	texts := make([]string, len(cmds))
	for i, c := range cmds {
		if strings.TrimSpace(c.Text) == "" || strings.ContainsAny(c.Text, "\r\n\x00") {
			return nil, ErrProtocol
		}
		texts[i] = req.Redact.Redact(c.Display())
	}
	var id [16]byte
	rand.Read(id[:])
	e := &execution[C]{req: req, commands: cmds, restore: restore, saveOnly: saveOnly, rec: Record{
		Schema:   SchemaVersion,
		Identity: Identity{Attempt: hex.EncodeToString(id[:]), Device: req.Plan.Target().Clone(), PlanID: req.Plan.Meta().ID, PlanDigest: digest, Baseline: req.Plan.Baseline()},
		Mode:     req.Mode, Status: StatusPlanned, Commands: texts, Started: req.Now().UTC(),
	}}
	if err := e.persist(ctx); err != nil {
		return nil, err
	}
	e.publish()
	return &Attempt[C]{state: e}, nil
}

// Operations are single-owner. A reentrant callback or competing attempt
// must fail immediately, never block the owner or observe a partial edit.
func (e *execution[C]) publish() {
	rec := e.rec.Clone()
	e.last.Store(&rec)
	e.busy.Store(false)
}

// Record returns a snapshot from the last completed call. During Execute
// callbacks it therefore returns the receipt preceding Execute.
func (a *Attempt[C]) Record() Record {
	if a == nil || a.state == nil {
		return Record{}
	}
	return a.state.last.Load().Clone()
}

// Execute reads the live model, applies the reviewed script at most once and
// persists readback evidence. The session owner must still call Finalize.
func (a *Attempt[C]) Execute(ctx context.Context, s Session[C]) (Record, error) {
	if a == nil || a.state == nil || s == nil {
		return Record{}, ErrProtocol
	}
	e := a.state
	if !e.busy.CompareAndSwap(false, true) {
		return a.Record(), ErrProtocol
	}
	defer e.publish()
	if e.started || e.finalized || e.err != nil {
		return e.rec.Clone(), ErrProtocol
	}
	e.started = true
	if err := e.execute(ctx, s); err != nil {
		return e.rec.Clone(), err
	}
	return e.rec.Clone(), nil
}

func (e *execution[C]) execute(ctx context.Context, s Session[C]) error {
	if err := ctx.Err(); err != nil {
		return e.fail(StagePrecheck, err)
	}
	before, err := s.Read(ctx)
	if err != nil {
		return e.fail(StagePrecheck, err)
	}
	readiness, err := e.req.Plan.Precheck(before)
	switch {
	case err != nil:
		return e.fail(StagePrecheck, err)
	case readiness == change.Satisfied:
		e.rec.Status = StatusSatisfied
		return nil
	case readiness != change.Ready:
		return e.fail(StagePrecheck, ErrProtocol)
	case e.req.Mode == ModeDryRun:
		e.rec.Status = StatusDryRun
		return nil
	}
	if e.saveOnly != "" {
		save := e.reviewedSave(s)
		if save == nil {
			return e.fail(StagePrecheck, failure.New(failure.CodeUnsupported, "save"))
		}
		// No writes preceded this read. The verified running digest is not
		// evidence that the startup file was independently read back.
		e.rec.Observed, err = e.req.Plan.Verify(before, before)
		if err != nil || e.rec.Observed != e.rec.Identity.Baseline {
			return e.fail(StageVerify, change.ErrUnverified)
		}
		if err := e.step(ctx, StageSave, string(e.saveOnly), save); err != nil {
			return err
		}
		e.rec.Status = StatusVerified
		return nil
	}
	if err := e.send(ctx, s); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return e.fail(StageVerify, err)
	}
	after, err := s.Read(ctx)
	if err != nil {
		return e.fail(StageVerify, err)
	}
	observed, err := e.req.Plan.Verify(before, after)
	if err != nil {
		return e.fail(StageVerify, err)
	}
	if !observed.Valid() {
		return e.fail(StageVerify, ErrProtocol)
	}
	e.rec.Observed = observed
	// Persist the verified observation, keeping the operation in flight
	// until health checks, save and session close have all succeeded.
	if err := e.detached(ctx); err != nil {
		return e.fail(StageJournal, err)
	}
	e.rec.Status = StatusVerified
	return nil
}

func (e *execution[C]) reauthorize(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if check := e.req.Reauthorize; check != nil {
		if err := check(e.rec.Identity.Device.Clone()); err != nil {
			return failure.Wrap(failure.CodeRejected, "apply: reauthorize", err)
		}
		// A call into the policy may have outlived the session or lease.
		return ctx.Err()
	}
	return nil
}

func (e *execution[C]) send(ctx context.Context, s Session[C]) error {
	if err := e.reauthorize(ctx); err != nil {
		return e.fail(StagePrecheck, err)
	}
	if name := e.restore; name != "" {
		restorer, ok := s.(interface {
			Rollback(ctx context.Context, name string) error
		})
		if !ok {
			return e.fail(StagePrecheck, failure.New(failure.CodeUnsupported, "restore"))
		}
		return e.step(ctx, StageRestore, name, func(ctx context.Context) error { return restorer.Rollback(ctx, name) })
	}
	if prep, ok := s.(WritePreparer); ok {
		if err := prep.PrepareWrites(ctx, slices.Clone(e.commands)); err != nil {
			return e.fail(StagePrecheck, err)
		}
	}
	if name := e.req.Checkpoint; name != "" {
		cp, ok := s.(interface {
			Checkpoint(ctx context.Context, name string) error
		})
		if !ok {
			return e.fail(StagePrecheck, failure.New(failure.CodeUnsupported, "checkpoint"))
		}
		if err := e.step(ctx, StageCheckpoint, name, func(ctx context.Context) error { return cp.Checkpoint(ctx, name) }); err != nil {
			return err
		}
	}
	for i, c := range e.commands {
		if err := e.write(ctx, s, i, c); err != nil {
			return err
		}
	}
	return nil
}

func (e *execution[C]) write(ctx context.Context, s Session[C], i int, c change.Command) error {
	if err := ctx.Err(); err != nil {
		return e.fail(StageWrite, err)
	}
	e.rec.Status, e.rec.Pending = StatusExecuting, &i
	if err := e.persist(ctx); err != nil {
		e.rec.Pending = nil
		return e.fail(StageJournal, err)
	}
	if err := e.reauthorize(ctx); err != nil {
		e.rec.Pending = nil
		return e.fail(StageWrite, err)
	}
	if err := s.Write(ctx, c); err != nil {
		return e.fail(StageWrite, err)
	}
	e.rec.Pending, e.rec.Acked = nil, i+1
	if err := e.detached(ctx); err != nil {
		return e.fail(StageJournal, err)
	}
	return nil
}

// Checkpoint journals a separately preflighted checkpoint for a platform
// whose checkpoint session precedes Execute. Normally use Request.Checkpoint.
func (a *Attempt[C]) Checkpoint(ctx context.Context, name string, fn func(context.Context) error) error {
	if a == nil || a.state == nil || fn == nil {
		return ErrProtocol
	}
	e := a.state
	if !e.busy.CompareAndSwap(false, true) {
		return ErrProtocol
	}
	defer e.publish()
	if e.started || e.finalized || e.err != nil || e.rec.Sent() || e.req.Mode != ModeExecute || e.req.Checkpoint != "" || !validCheckpoint(name) {
		return ErrProtocol
	}
	return e.step(ctx, StageCheckpoint, name, fn)
}

func (e *execution[C]) reviewedSave(session any) func(context.Context) error {
	switch saver := session.(type) {
	case interface {
		SaveReviewedWithReceipt(ctx context.Context, digest evidence.Digest) (SaveReceipt, error)
	}:
		return func(ctx context.Context) error {
			return e.saved(saver.SaveReviewedWithReceipt(ctx, e.saveOnly))
		}
	case interface {
		SaveReviewed(ctx context.Context, digest evidence.Digest) error
	}:
		return func(ctx context.Context) error { return saver.SaveReviewed(ctx, e.saveOnly) }
	}
	return nil
}

func (e *execution[C]) saved(receipt SaveReceipt, err error) error {
	e.rec.SaveReceipt = &receipt
	if err == nil && (!receipt.Attempted || !receipt.Sent || !receipt.Confirmed || receipt.Uncertain) {
		return change.ErrUnverified
	}
	return err
}

// ObserveStartup records an independent comparison of startup configuration
// with the observed running fingerprint on an already satisfied device. The
// caller owns both reads. No command was sent or acknowledged by this attempt.
// Finalize persists the result, including a negative or unavailable comparison.
func (a *Attempt[C]) ObserveStartup(ctx context.Context, observed evidence.Digest, verified bool) error {
	if a == nil || a.state == nil || !observed.Valid() {
		return ErrProtocol
	}
	e := a.state
	if !e.busy.CompareAndSwap(false, true) {
		return ErrProtocol
	}
	defer e.publish()
	if !e.started || e.finalized || e.err != nil || e.req.Mode != ModeExecute ||
		e.rec.Status != StatusSatisfied || e.rec.Sent() || e.rec.SaveReceipt != nil {
		return ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return e.fail(StageSave, err)
	}
	e.rec.Observed = observed
	e.rec.SaveReceipt = &SaveReceipt{StartupVerified: verified}
	if !verified {
		return e.fail(StageSave, failure.New(failure.CodeUnconfirmed, "apply: startup comparison"))
	}
	return nil
}

// SaveWithReceipt records the device response with the acknowledged or
// uncertain step. The callback runs only after durable intent and authorization.
func (a *Attempt[C]) SaveWithReceipt(ctx context.Context, fn func(context.Context) (SaveReceipt, error)) error {
	if fn == nil {
		return ErrProtocol
	}
	return a.Save(ctx, func(ctx context.Context) error {
		return a.state.saved(fn(ctx))
	})
}

// Save journals one save after successful verification, before finalization.
func (a *Attempt[C]) Save(ctx context.Context, fn func(context.Context) error) error {
	if a == nil || a.state == nil || fn == nil {
		return ErrProtocol
	}
	e := a.state
	if !e.busy.CompareAndSwap(false, true) {
		return ErrProtocol
	}
	defer e.publish()
	if e.finalized || e.rec.Status != StatusVerified || e.err != nil || slices.ContainsFunc(e.rec.Steps, func(s Step) bool { return s.Stage == StageSave }) {
		return ErrProtocol
	}
	return e.step(ctx, StageSave, "", fn)
}

func (e *execution[C]) step(ctx context.Context, stage Stage, name string, fn func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return e.fail(stage, err)
	}
	status := e.rec.Status
	e.rec.Status = StatusExecuting
	index := len(e.rec.Steps)
	e.rec.Steps = append(e.rec.Steps, Step{Stage: stage, Name: name})
	if err := e.persist(ctx); err != nil {
		e.rec.Steps = e.rec.Steps[:index]
		return e.fail(StageJournal, err)
	}
	if err := e.reauthorize(ctx); err != nil {
		e.rec.Steps = e.rec.Steps[:index]
		return e.fail(stage, err)
	}
	if err := fn(ctx); err != nil {
		return e.fail(stage, err)
	}
	e.rec.Steps[index].Acked = true
	if err := e.detached(ctx); err != nil {
		return e.fail(StageJournal, err)
	}
	if status == StatusVerified {
		e.rec.Status = status
	}
	return nil
}

func (e *execution[C]) persist(ctx context.Context) error {
	if err := e.req.Journal.Write(ctx, e.rec.Clone()); err != nil {
		return failure.Wrap(failure.CodeStorage, "apply: journal", err)
	}
	return nil
}

func (e *execution[C]) detached(ctx context.Context) error {
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.req.PersistTimeout)
	defer cancel()
	return e.persist(pctx)
}
