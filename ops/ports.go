package ops

import (
	"context"
	"net/netip"
	"slices"
	"time"

	"github.com/gatework/netops/budget"
	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/change"
	"github.com/gatework/netops/config"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
)

// Session is an open device session. *connector.Session implements it.
type Session interface {
	// Collect runs read commands; a rejected command is a failed output, not
	// an error.
	Collect(ctx context.Context, commands []string) (capture.Capture, error)
}

// BoundedSession charges each command response against the request budget
// before retaining it. Implementations return earlier completed outputs if a
// later command exceeds the budget.
type BoundedSession interface {
	CollectBounded(ctx context.Context, commands []string, b *budget.Budget) (capture.Capture, error)
}

// Writer issues reviewed configuration commands.
type Writer interface {
	// Write sends one configuration command.
	Write(ctx context.Context, cmd change.Command) error
}

// Saver persists a verified configuration.
type Saver interface {
	// Save persists the running configuration.
	Save(ctx context.Context) error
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
	// CanConnect reports whether credentials exist for d.
	CanConnect(ctx context.Context, d device.Device) bool
}

// Snapshots stores captures. store/snapshot.Store implements it.
type Snapshots interface {
	Load(ctx context.Context, host netip.Addr) (capture.Capture, bool, error)
	Merge(ctx context.Context, fresh capture.Capture) (capture.Capture, error)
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

// Commands returns the distinct commands of dims for d, in dims order.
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
