package apply

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/secret"
)

// SchemaVersion is the version of the Record document.
const SchemaVersion = 2

// ErrProtocol reports a request that breaks the contract.
var ErrProtocol = errors.New("apply: invalid request")

// Status is the state of an execution.
type Status string

// Execution statuses. Verified, Satisfied and DryRun are successes; Failed
// means nothing was sent; Uncertain means something may have been sent.
const (
	StatusPlanned   Status = "planned"
	StatusExecuting Status = "executing"
	StatusVerified  Status = "verified"
	StatusSatisfied Status = "satisfied"
	StatusDryRun    Status = "dry_run"
	StatusFailed    Status = "failed"
	StatusUncertain Status = "uncertain"
)

// Success reports whether s ends an execution successfully.
func (s Status) Success() bool {
	return s == StatusVerified || s == StatusSatisfied || s == StatusDryRun
}

// Final reports whether s ends an execution.
func (s Status) Final() bool {
	return s.Success() || s == StatusFailed || s == StatusUncertain
}

// Stage is where an execution failed.
type Stage string

// Execution stages.
const (
	StageJournal    Stage = "journal"
	StagePrecheck   Stage = "precheck"
	StageWrite      Stage = "write"
	StageVerify     Stage = "verify"
	StageClose      Stage = "close"
	StageOpen       Stage = "open"
	StageHealth     Stage = "health"
	StageCheckpoint Stage = "checkpoint"
	StageSave       Stage = "save"
	StageRestore    Stage = "restore"
	StageLease      Stage = "lease"
)

// Mode selects execution or a dry run.
type Mode string

// Modes.
const (
	ModeExecute Mode = "execute"
	ModeDryRun  Mode = "dry_run"
)

// Identity names what is being executed.
type Identity struct {
	Attempt    string          `json:"attempt"`
	Device     device.Device   `json:"device"`
	PlanID     string          `json:"plan_id"`
	PlanDigest evidence.Digest `json:"plan_digest"`
	Baseline   evidence.Digest `json:"baseline"`
}

// Diagnostic is one classified failure cause.
type Diagnostic struct {
	Code  failure.Code `json:"code"`
	Stage Stage        `json:"stage"`
}

// SaveReceipt separates the command write, positive vendor acknowledgement
// and independent verification of the persisted configuration. A receipt must
// be examined even on error. An uncertain outcome must never be retried blindly.
type SaveReceipt struct {
	Attempted       bool `json:"attempted"`
	Sent            bool `json:"sent"`
	Confirmed       bool `json:"confirmed"`
	StartupVerified bool `json:"startup_verified"`
	Uncertain       bool `json:"uncertain"`
}

// Step is a non-command device operation. Until Acked is durable, a
// checkpoint, restore or save may have reached the device.
type Step struct {
	Stage Stage  `json:"stage"`
	Name  string `json:"name,omitempty"`
	Acked bool   `json:"acked"`
}

// Record is the journaled state of one execution.
type Record struct {
	SaveReceipt *SaveReceipt    `json:"save_receipt,omitempty"`
	Steps       []Step          `json:"steps,omitempty"`
	Schema      int             `json:"schema"`
	Identity    Identity        `json:"identity"`
	Mode        Mode            `json:"mode"`
	Status      Status          `json:"status"`
	Commands    []string        `json:"commands"` // redacted
	Pending     *int            `json:"pending,omitempty"`
	Acked       int             `json:"acked"`
	Observed    evidence.Digest `json:"observed,omitempty"`
	Failure     failure.Code    `json:"failure,omitempty"`
	Stage       Stage           `json:"stage,omitempty"`
	Diagnostics []Diagnostic    `json:"diagnostics,omitempty"`
	Started     time.Time       `json:"started"`
	Finished    time.Time       `json:"finished,omitzero"`
	// Unconfirmed is set when the final record could not be persisted; the
	// journal may show an earlier state.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
}

// Sent reports whether any command or step may have reached the device.
func (r Record) Sent() bool { return r.Pending != nil || r.Acked > 0 || len(r.Steps) != 0 }

// Clone returns an independent copy of the record, including device labels and pending intent.
func (r Record) Clone() Record {
	if r.SaveReceipt != nil {
		receipt := *r.SaveReceipt
		r.SaveReceipt = &receipt
	}
	r.Commands = slices.Clone(r.Commands)
	r.Steps = slices.Clone(r.Steps)
	r.Diagnostics = slices.Clone(r.Diagnostics)
	if r.Pending != nil {
		p := *r.Pending
		r.Pending = &p
	}
	r.Identity.Device = r.Identity.Device.Clone()
	return r
}

// Plan is what an Attempt executes. change.Plan satisfies it.
type Plan[C any] interface {
	Meta() change.Meta
	Target() device.Device
	Baseline() evidence.Digest
	Digest() (evidence.Digest, error)
	Commands() []change.Command
	Precheck(before C) (change.Readiness, error)
	Verify(before, after C) (evidence.Digest, error)
}

// CheckpointPlan optionally selects a reviewed native restoration, in place
// of commands. Its digest must bind the checkpoint name and source receipt.
type CheckpointPlan interface {
	RestoreCheckpoint() string
}

// Session is an open device session: it reads the model the plan is
// checked against and writes one command, returning once the device has
// accepted it.
type Session[C any] interface {
	Read(ctx context.Context) (C, error)
	Write(ctx context.Context, cmd change.Command) error
}

// WritePreparer optionally checks the complete reviewed batch. It runs
// after a successful live precheck and before the first durable intent.
// Implementations may reject a batch, but cannot change the approved plan.
type WritePreparer interface {
	PrepareWrites(ctx context.Context, commands []change.Command) error
}

// Journal persists execution records. Write must be durable when it
// returns nil.
type Journal interface {
	Write(ctx context.Context, r Record) error
}

// DefaultPersistTimeout bounds journal writes after cancellation.
const DefaultPersistTimeout = 10 * time.Second

// Request is one execution.
type Request[C any] struct {
	Plan Plan[C]
	// Reauthorize rechecks the captured target before live write preflight
	// and after each durable intent, just before invoking the device. It
	// does not replace initial authorization or run on read-only attempts.
	Reauthorize func(device.Device) error
	// Checkpoint is the name of the checkpoint to take after live preflight.
	Checkpoint string
	Journal    Journal
	Mode       Mode
	// Redact removes secrets from journaled commands in addition to
	// masking sensitive ones.
	Redact secret.Redactor
	// Classify maps errors to codes; nil uses failure.Classify.
	Classify func(error) []failure.Code
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	// PersistTimeout bounds journal writes that must survive cancellation;
	// zero uses DefaultPersistTimeout.
	PersistTimeout time.Duration
}
