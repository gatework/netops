package ops

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

// CommandSet groups the logical reads needed by each dimension. Repeating a
// string does not request a second execution in this round.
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

// PlannedProbes coordinates dependent reads on an open session. The trusted
// probe provider, never the session, can extend the frozen command list. It
// must append the discovered commands to ProbeCommands for this device before
// returning. Use CollectStage for physical reads so each exchange is bound and
// budgeted exactly once. Reused observations retain their original proofs.
//
// A plan using previously obtained answers can also implement
// ReusedCommands(d device.Device) (commands map[string]bool, noAttempt bool).
// Return noAttempt only when the entire plan avoided device access, including
// any configuration read. This preserves the actual attempt and backoff history.
type PlannedProbes interface {
	Probes
	RunPlan(ctx context.Context, s Session, d device.Device, commands []string) (capture.Capture, error)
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
// An observed command is shared across stages, including a failed answer.
// Call RunProbes again for a new physical sample and distinct collection ID.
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
		part, err := CollectStage(ctx, s, d, commands)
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
	// Reconcile the returned capture against charges made during the call.
	// An external session that forgets a charge cannot publish excess output.
	scoped, charge := budget.Track(ctx, d.Mgmt)
	c, err := s.Collect(scoped, commands, b)
	if b == nil {
		return c, err
	}
	return accountCapture(c, err, charge)
}

func accountCapture(c capture.Capture, err error, charge func(int64) error) (capture.Capture, error) {
	for i, o := range c.Outputs {
		if limit := charge(int64(len(o.Raw))); limit != nil {
			c.Outputs = slices.Clone(c.Outputs[:i])
			return c, errors.Join(limit, err)
		}
	}
	return c, err
}

// CollectStage reads a physical stage of a dependent probe plan. It freezes
// the request, charges the operation budget and binds the response to this
// exchange. A rejected command is returned in the capture. The session error
// separately tells the caller when to stop issuing independent commands.
func CollectStage(ctx context.Context, s Session, d device.Device, commands []string) (capture.Capture, error) {
	if err := ctx.Err(); err != nil {
		return capture.Capture{}, err
	}
	if len(commands) == 0 {
		return BindCapture(d, capture.Capture{}, nil)
	}
	c, err := readCommands(ctx, s, d, slices.Clone(commands))
	c, err = BindCapture(d, c, err)
	c = stampCollection(s, c)
	return filterCommands(c, commands, err)
}

// Bind a physical exchange once, retaining adverse evidence even when the
// session reports a match. Input payloads alone cannot attest a live identity.
func stampCollection(s Session, c capture.Capture) capture.Capture {
	if c.Empty() {
		return c
	}
	identity := cache.IdentityUnavailable
	if reporter, ok := s.(IdentityReporter); ok {
		if observed := reporter.Identity(); observed.Valid() {
			identity = observed
		}
	}
	id := rand.Text()
	c = cloneCapture(c)
	for i, o := range c.Outputs {
		status := identity
		if o.Identity == cache.IdentityMismatch {
			status = cache.IdentityMismatch
		} else if status != cache.IdentityMismatch && o.Identity != "" && o.Identity != cache.IdentityMatched {
			status = cache.IdentityUnavailable
		}
		c.Outputs[i].Identity, c.Outputs[i].CollectionID = status, id
	}
	return c
}

func filterCommands(c capture.Capture, commands []string, err error) (capture.Capture, error) {
	if c.Empty() {
		return c, err
	}
	counts := make(map[string]int, len(commands))
	for _, cmd := range commands {
		counts[cmd] = 0
	}
	for _, o := range c.Outputs {
		if _, ok := counts[o.Command]; ok {
			counts[o.Command]++
		}
	}
	invalid := func(o capture.Output) bool {
		return counts[o.Command] != 1 || o.Identity != "" && !o.Identity.Valid() || o.Identity == cache.IdentityMatched && o.CollectionID == ""
	}
	if slices.ContainsFunc(c.Outputs, invalid) {
		c.Outputs = slices.DeleteFunc(slices.Clone(c.Outputs), invalid)
		err = errors.Join(failure.New(failure.CodeProtocol, "collect").Because("unexpected_command"), err)
	}
	return c, err
}

func runPlan(ctx context.Context, s Session, d device.Device, p Probes, dims []evidence.Dimension, commands []string) (capture.Capture, error) {
	plan, ok := p.(PlannedProbes)
	if !ok {
		c, err := CollectStage(ctx, s, d, commands)
		return c, errors.Join(err, checkCommands(c, commands))
	}
	c, err := plan.RunPlan(ctx, s, d.Clone(), slices.Clone(commands))
	c, err = BindCapture(d, c, err)
	required := Commands(plan, d, dims)
	if len(required) < len(commands) || !slices.Equal(commands, required[:len(commands)]) {
		return capture.Capture{}, errors.Join(failure.New(failure.CodeProtocol, "collect").Because("changed_probe_plan"), err)
	}
	c, err = filterCommands(c, required, err)
	return c, errors.Join(err, checkCommands(c, required))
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
		cmds := dimensionCommands(p, d, dim)
		proofs := make([]cache.CommandReceipt, 0, len(cmds))
		for _, cmd := range cmds {
			o, ok := outputs[cmd]
			cr := cache.CommandReceipt{CollectionID: o.CollectionID, Identity: o.Identity, Command: cmd, Source: source, ObservedAt: o.RecordedAt, Failure: o.Failure}
			if !ok {
				cr.Source = cache.SourceUnavailable
				cr.Failure = r.Failure
				// Retain the negative identity proof even when the body was
				// rejected. Command, dimension and member must agree on replay.
				if cr.Failure == failure.CodeDrifted {
					cr.Identity = cache.IdentityMismatch
				}
				if cr.Failure == "" {
					cr.Failure = failure.CodeIncomplete
				}
			} else {
				if _, seen := digests[cmd]; !seen {
					digests[cmd] = o.Digest()
				}
				cr.Digest = digests[cmd]
			}
			proofs = append(proofs, cr)
		}
		r.Dimensions = append(r.Dimensions, cache.SummarizeCommands(dim, proofs))
	}
	r.Identity = cache.ObservationIdentity(r.Dimensions)
	return r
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
