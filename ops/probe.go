package ops

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gatework/netops/budget"
	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/failure"
)

// CommandSet groups read commands by the dimension they jointly observe.
type CommandSet map[evidence.Dimension][]string

// Commands returns all commands for a dimension.
func (p CommandSet) Commands(_ device.Device, dim evidence.Dimension) []string { return p[dim] }

// Command returns the first command for single-command consumers.
func (p CommandSet) Command(d device.Device, dim evidence.Dimension) (string, bool) {
	return firstCommand(p.Commands(d, dim))
}

// ProbeCommands allows a platform to supply several commands for one dimension.
type ProbeCommands func(device.Device, evidence.Dimension) []string

// Commands returns all commands for a dimension.
func (p ProbeCommands) Commands(d device.Device, dim evidence.Dimension) []string { return p(d, dim) }

// Command returns the first command for single-command consumers.
func (p ProbeCommands) Command(d device.Device, dim evidence.Dimension) (string, bool) {
	return firstCommand(p(d, dim))
}
func firstCommand(cmds []string) (string, bool) {
	if len(cmds) == 0 {
		return "", false
	}
	return cmds[0], true
}

func dimensionCommands(p Probes, d device.Device, dim evidence.Dimension) []string {
	return Commands(p, d, []evidence.Dimension{dim})
}

// ProbeCommands lists the commands required by the selected dimensions.
func (p CommandSet) ProbeCommands(d device.Device, dims []evidence.Dimension) []string {
	return ProbeCommands(p.Commands).ProbeCommands(d, dims)
}

// ProbeCommands lists the commands required by the selected dimensions.
func (p ProbeCommands) ProbeCommands(d device.Device, dims []evidence.Dimension) []string {
	var out []string
	for _, dim := range dims {
		out = append(out, p(d, dim)...)
	}
	return out
}

// ProbeStage is an ordered group of reads in an already-open session. When
// can select follow-up reads using evidence returned by earlier stages.
type ProbeStage struct {
	Dimension evidence.Dimension
	Commands  []string
	When      func(capture.Capture) bool
}

// RunProbes keeps successful and rejected outputs and stops issuing commands
// on a session error. Rejected commands do not abort independent stages.
func RunProbes(ctx context.Context, s Session, d device.Device, plan []ProbeStage) (capture.Capture, error) {
	all := capture.Capture{Host: d.Mgmt.Unmap(), DeviceKey: cache.DeviceKey(d, d.Labels["view"])}
	var errs []error
	for _, stage := range plan {
		if stage.When != nil && !stage.When(cloneCapture(all)) {
			continue
		}
		var commands []string
		for _, cmd := range stage.Commands {
			if _, seen := all.Output(cmd); !seen && !slices.Contains(commands, cmd) {
				commands = append(commands, cmd)
			}
		}
		if len(commands) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return all, errors.Join(append(errs, err)...)
		}
		part, err := collectCommands(ctx, s, d, commands)
		if failure.Primary(err) == failure.CodeProtocol && part.Empty() {
			return capture.Capture{}, err
		}
		if part.Prompt != "" {
			all.Prompt = part.Prompt
		}
		all.Outputs = append(all.Outputs, part.Outputs...)
		if err != nil {
			return all, errors.Join(append([]error{err}, errs...)...)
		}
		if e := checkCommands(part, commands); e != nil {
			errs = append(errs, e)
		}
	}
	return all, errors.Join(errs...)
}

func readCommands(ctx context.Context, s Session, d device.Device, commands []string) (capture.Capture, error) {
	b := budget.FromContext(ctx)
	if b == nil {
		return s.Collect(ctx, commands)
	}
	if bounded, ok := s.(BoundedSession); ok {
		return bounded.CollectBounded(ctx, commands, b)
	}
	// A legacy Session may forward to a budget-aware connector.
	// Track charges on this call only, including nested collectors.
	scoped, charge := budget.Track(ctx, d.Mgmt)
	c, err := s.Collect(scoped, commands)
	for i, o := range c.Outputs {
		if limit := charge(int64(len(o.Raw))); limit != nil {
			c.Outputs = slices.Clone(c.Outputs[:i])
			return c, errors.Join(limit, err)
		}
	}
	return c, err
}

// Freeze the request across the session boundary. A custom session must not
// be able to expand its own authority by changing the slice it receives.
func collectCommands(ctx context.Context, s Session, d device.Device, commands []string) (capture.Capture, error) {
	c, err := readCommands(ctx, s, d, slices.Clone(commands))
	c, err = BindCapture(d, c, err)
	if c.Empty() {
		return c, err
	}
	allowed := make(map[string]bool, len(commands))
	for _, cmd := range commands {
		allowed[cmd] = true
	}
	out := c
	out.Outputs = make([]capture.Output, 0, len(c.Outputs))
	for _, o := range c.Outputs {
		if allowed[o.Command] {
			out.Outputs = append(out.Outputs, o)
		}
	}
	if len(out.Outputs) != len(c.Outputs) {
		err = errors.Join(failure.New(failure.CodeProtocol, "collect").Because("unexpected_command"), err)
	}
	return out, err
}

func checkCommands(c capture.Capture, cmds []string) error {
	for _, cmd := range cmds {
		o, ok := c.Output(cmd)
		if !ok {
			return failure.New(failure.CodeIncomplete, "collect")
		}
		if !o.OK() {
			return failure.New(o.Failure, "collect")
		}
	}
	return nil
}

// CollectionReceipt is the result of a single device collection.
type CollectionReceipt = cache.Receipt

// Receipt derives payload-free command and dimension coverage. Callers set
// Stored only after the observed evidence has been persisted.
func Receipt(d device.Device, p Probes, dims []evidence.Dimension, c capture.Capture, source cache.Source, err error) cache.Receipt {
	r := cache.Receipt{Device: d.Clone(), Source: source, Failure: failure.Primary(err)}
	outputs := commandOutputs(c)
	digests := make(map[string]evidence.Digest)
	for _, dim := range dims {
		dr := cache.DimensionReceipt{Dimension: dim, Source: source, Status: evidence.StatusUnsupported}
		cmds := dimensionCommands(p, d, dim)
		var answered int
		for _, cmd := range cmds {
			o, ok := outputs[cmd]
			cr := cache.CommandReceipt{Command: cmd, Source: source, ObservedAt: o.RecordedAt, Failure: o.Failure}
			if !ok {
				cr.Source = cache.SourceUnavailable
				cr.Failure = r.Failure
				if cr.Failure == "" {
					cr.Failure = failure.CodeIncomplete
				}
			} else {
				if _, seen := digests[cmd]; !seen {
					digests[cmd] = o.Digest()
				}
				cr.Digest = digests[cmd]
				answered++
			}
			dr.Commands = append(dr.Commands, cr)
		}
		if answered == 0 {
			dr.Source = cache.SourceUnavailable
		}
		summarizeCommands(&dr)
		r.Dimensions = append(r.Dimensions, dr)
	}
	return r
}

// summarizeCommands derives coverage from the commands admitted for this dimension.
func summarizeCommands(dim *cache.DimensionReceipt) {
	successes := 0
	timed := true
	var oldest time.Time
	for _, cmd := range dim.Commands {
		if cmd.Failure != "" {
			continue
		}
		successes++
		timed = timed && !cmd.ObservedAt.IsZero()
		if oldest.IsZero() || cmd.ObservedAt.Before(oldest) {
			oldest = cmd.ObservedAt
		}
	}
	dim.ObservedAt = time.Time{}
	if timed {
		dim.ObservedAt = oldest
	}
	switch {
	case len(dim.Commands) == 0:
		dim.Status = evidence.StatusUnsupported
	case successes == 0:
		dim.Status = evidence.StatusFailed
	case successes < len(dim.Commands):
		dim.Status = evidence.StatusPartial
	default:
		dim.Status = evidence.StatusComplete
	}
}

// BindCapture checks asserted identities before assigning missing fields.
// A conflicting response is never retained, even on a partial read.
func BindCapture(d device.Device, c capture.Capture, err error) (capture.Capture, error) {
	key := cache.DeviceKey(d, d.Labels["view"])
	if !d.Mgmt.IsValid() || c.Host.IsValid() && c.Host.Unmap() != d.Mgmt.Unmap() || c.DeviceKey != "" && c.DeviceKey != key {
		mismatch := failure.New(failure.CodeProtocol, "collect").Because("capture_identity_mismatch")
		return capture.Capture{}, errors.Join(mismatch, err)
	}
	if err == nil || !c.Empty() {
		c.Host = d.Mgmt.Unmap()
		c.DeviceKey = key
	}
	return c, err
}
