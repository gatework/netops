package ops

import (
	"context"
	"net/netip"
	"slices"
	"time"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
)

// Session is an open device session. *connector.Session implements it.
type Session interface {
	// Collect charges each response to b before retaining it (nil disables
	// the explicit limit). An existing request budget always takes precedence.
	// Rejections are failed outputs. A session or budget error stops collection
	// and preserves preceding outputs.
	Collect(ctx context.Context, commands []string, b *budget.Budget) (capture.Capture, error)
}

// IdentityReporter exposes the session's inventory check, including on read-only
// devices where lack of positive identity forbids changes but permits diagnostics.
type IdentityReporter interface {
	Identity() cache.IdentityStatus
}

// Writer issues reviewed configuration commands.
type Writer interface {
	// Write sends one configuration command.
	Write(ctx context.Context, cmd change.Command) error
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

// ReviewedSaver verifies a procedure before the first configuration write
// and rechecks it at dispatch. The implementation must synchronously call
// beforeSend once immediately before entering the transport and abort on error.
type ReviewedSaver interface {
	CheckSave(ctx context.Context, approved evidence.Digest) error
	SaveReviewed(ctx context.Context, approved evidence.Digest, beforeSend func(context.Context) error) (SaveReceipt, error)
}

// Checkpointer manages platform checkpoints and approved restoration.
type Checkpointer interface {
	// CanCheckpoint reports whether Checkpoint and Rollback are supported.
	CanCheckpoint() bool
	Checkpoint(ctx context.Context, name string) error
	Rollback(ctx context.Context, name string) error
}

// Dialer opens sessions. (*connector.Dialer).Port returns this adapter.
type Dialer interface {
	// Open runs fn with a session on d and reports the operation error and
	// the session close error separately.
	Open(ctx context.Context, d device.Device, fn func(context.Context, Session) error) (opErr, closeErr error)
	// CheckCredentials validates access without dialing and preserves provider errors.
	CheckCredentials(ctx context.Context, d device.Device) error
}

// Snapshots stores captures. store/snapshot.Store implements it.
type Snapshots interface {
	Load(ctx context.Context, host netip.Addr) (capture.Capture, bool, error)
	MergeReport(ctx context.Context, fresh capture.Capture) (capture.Capture, cache.MergeReport, error)
	Status(ctx context.Context, host netip.Addr) (cache.Status, bool, error)
	SetStatus(ctx context.Context, host netip.Addr, st cache.Status) error
}

// Archive stores configuration versions. store/archive.Archive implements
// it.
type Archive interface {
	Put(ctx context.Context, b config.Backup) (config.Archived, error)
}

// Probes maps a dimension to the ordered commands that collect it on a device.
type Probes interface {
	ProbeCommands(d device.Device, dims []evidence.Dimension) []string
}

// OptionalProbes adds a separate best-effort read after the required probes.
// Its output never satisfies a missing required command or changes the cache
// dimensions. Only the probe definition can opt in, never the session.
type OptionalProbes interface {
	Probes
	OptionalCommands(d device.Device) []string
}

// ProbeTable is a platform-independent Probes.
type ProbeTable map[evidence.Dimension]string

// ProbeCommands returns the configured commands in dimension order.
func (t ProbeTable) ProbeCommands(_ device.Device, dims []evidence.Dimension) []string {
	var out []string
	for _, dim := range dims {
		if c := t[dim]; c != "" {
			if out == nil {
				out = make([]string, 0, len(dims))
			}
			out = append(out, c)
		}
	}
	return out
}

// Commands returns distinct command strings in first-requested order. A
// logical probe shared across dimensions is executed once. To sample at
// different times, run separate rounds and retain the receipt from each.
func Commands(p Probes, d device.Device, dims []evidence.Dimension) []string {
	// The built-in tables only read the dimensions. Other providers can
	// retain both slices and labels, so isolate those callbacks.
	switch p.(type) {
	case ProbeTable, CommandSet:
	default:
		d, dims = d.Clone(), slices.Clone(dims)
	}
	commands := p.ProbeCommands(d, dims)
	if len(commands) == 0 {
		return nil
	}
	out := make([]string, 0, len(commands))
	seen := make(map[string]bool, len(commands))
	for _, c := range commands {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// Recorded returns the oldest required answer per dimension. Dimensions
// missing a successful timestamped answer are omitted.
func Recorded(p Probes, d device.Device, c capture.Capture, dims []evidence.Dimension) map[evidence.Dimension]time.Time {
	return recordedBy(p, d, c, dims, time.Time{})
}

// recordedBy only admits dimensions whose every command has a usable observation time.
func recordedBy(p Probes, d device.Device, c capture.Capture, dims []evidence.Dimension, until time.Time) map[evidence.Dimension]time.Time {
	out := make(map[evidence.Dimension]time.Time, len(dims))
	outputs := commandOutputs(c)
	for _, dim := range dims {
		var oldest time.Time
		for _, cmd := range dimensionCommands(p, d, dim) {
			o, ok := outputs[cmd]
			if !ok || !o.OK() || o.RecordedAt.IsZero() || (!until.IsZero() && o.RecordedAt.After(until)) {
				oldest = time.Time{}
				break
			}
			if oldest.IsZero() || o.RecordedAt.Before(oldest) {
				oldest = o.RecordedAt
			}
		}
		if !oldest.IsZero() {
			out[dim] = oldest
		}
	}
	return out
}

// commandOutputs indexes each command's last response, including failures.
func commandOutputs(c capture.Capture) map[string]capture.Output {
	out := make(map[string]capture.Output, len(c.Outputs))
	for _, o := range c.Outputs {
		out[o.Command] = o
	}
	return out
}

func clock(now func() time.Time) func() time.Time {
	if now == nil {
		return time.Now
	}
	return now
}
