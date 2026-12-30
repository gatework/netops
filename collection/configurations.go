package collection

import (
	"context"
	"errors"
	"io/fs"

	"slices"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/inventory"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/environment"
	"github.com/gatework/netops/v2/store/snapshot"
)

// Configurations reads verified running configurations using one network profile.
// Use OpenConfigurations to load an inventory. The zero value rejects every read.
type Configurations struct {
	inventory       *device.Inventory
	dialer          ops.Dialer
	paths           bootstrap.StoragePaths
	database        string
	ttl             time.Duration
	requireIdentity bool
}

// Option selects acquisition constraints. The archive is always read-only in offline mode.
type Option func(*Configurations)

// RequireIdentity prevents a live session with no verifiable hostname from
// advancing the configuration archive. An explicit mismatch is always refused.
func RequireIdentity() Option { return func(c *Configurations) { c.requireIdentity = true } }

// OpenConfigurations loads the inventory and resolves local storage paths.
// Only a live read or an automatic refresh opens a session. A nil dialer
// permits offline reads and cache hits only.
func OpenConfigurations(ctx context.Context, env bootstrap.Env, profile bootstrap.Environment, dialer ops.Dialer) (*Configurations, error) {
	return OpenConfigurationsWithOptions(ctx, env, profile, dialer)
}

// OpenConfigurationsWithOptions applies acquisition constraints before the
// configuration source is shared with readers.
func OpenConfigurationsWithOptions(ctx context.Context, env bootstrap.Env, profile bootstrap.Environment, dialer ops.Dialer, options ...Option) (*Configurations, error) {
	inv, err := inventory.ReadFile(ctx, profile.Inventory)
	if err != nil {
		return nil, err
	}
	var db string
	if root := env.DatabaseTarget(env.EnvironmentName(&profile)); root != "" {
		db, err = environment.Path(root, env.EnvironmentName(&profile))
		if err != nil {
			return nil, err
		}
	}
	c := &Configurations{
		inventory: inv,
		dialer:    dialer,
		paths:     profile.Storage(),
		database:  db,
		ttl:       profile.ConfigTTL,
	}
	for _, apply := range options {
		apply(c)
	}
	return c, nil
}

// Inventory returns the shared read-only inventory selected at open time.
func (c *Configurations) Inventory() *device.Inventory {
	if c == nil {
		return nil
	}
	return c.inventory
}

// WithOfflineView groups offline reads under one checked environment
// generation. The callback must not retain its context or publish results
// before the generation check succeeds.
func (c *Configurations) WithOfflineView(ctx context.Context, targets []device.Device, fn func(context.Context) error) error {
	if c.database == "" {
		return fn(ctx)
	}
	return environment.WithConfigurationView(ctx, c.database, targets, fn)
}

// Read resolves one inventory member under the selected policy.
func (c *Configurations) Read(ctx context.Context, d device.Device, mode cache.Mode) (archive.Observation, error) {
	obs, _, err := c.read(ctx, d, mode, 0, nil)
	return obs, err
}

// ReadWithin performs a verified live acquisition unless a successful
// observation meets both maxAge and the configured TTL. Zero forces a refresh.
func (c *Configurations) ReadWithin(ctx context.Context, d device.Device, maxAge time.Duration) (archive.Observation, error) {
	if c == nil || maxAge < 0 {
		return archive.Observation{}, failure.New(failure.CodeInvalid, "configuration age")
	}
	if c.ttl > 0 {
		maxAge = min(maxAge, c.ttl)
	}
	strict := *c
	strict.requireIdentity = true
	obs, _, err := strict.read(ctx, d, cache.ModeLive, maxAge, nil)
	return obs, err
}

// ReadAnnotated reads live and lets annotate add same-session evidence to
// the verified text before archival. An annotation error invalidates this
// observation. The callback must not retain the session.
func (c *Configurations) ReadAnnotated(ctx context.Context, d device.Device, annotate func(context.Context, ops.Session, string) (string, error)) (archive.Observation, error) {
	obs, _, err := c.read(ctx, d, cache.ModeLive, 0, annotate)
	return obs, err
}

// Collect reads live and runs optional dependent probes on the same session.
// A probe failure leaves the verified configuration usable. Command evidence
// includes partial responses on failure. The probe must not retain the session.
func (c *Configurations) Collect(ctx context.Context, d device.Device, probe func(context.Context, ops.Session, string) (capture.Capture, error)) (capture.Capture, error) {
	d = d.Clone()
	var rest capture.Capture
	var probeErr error
	obs, out, err := c.read(ctx, d, cache.ModeLive, 0, func(ctx context.Context, s ops.Session, text string) (string, error) {
		if probe != nil {
			rest, probeErr = probe(ctx, s, text)
			rest, probeErr = ops.BindCapture(d, rest, probeErr)
			if slices.ContainsFunc(rest.Outputs, func(o capture.Output) bool { return o.Identity == cache.IdentityMismatch }) {
				return "", failure.New(failure.CodeDrifted, "runtime observations").Because("identity_mismatch")
			}
		}
		return text, nil
	})
	out.Outputs = append(out.Outputs, rest.Outputs...)
	err = errors.Join(err, probeErr)
	// Do not merge a rejected physical identity into this device's runtime
	// snapshot. The attempt receipt still records why the refresh failed.
	if obs.Receipt != nil && (obs.Receipt.Identity == cache.IdentityMismatch || c.requireIdentity && obs.Receipt.Identity != cache.IdentityMatched) {
		return capture.Capture{}, err
	}
	if len(out.Outputs) > 0 {
		persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		raw, saveErr := snapshot.OpenDevice(c.paths.Cache, d)
		if saveErr == nil {
			saveErr = raw.MergeCommands(persist, out)
		}
		if saveErr != nil {
			err = errors.Join(err, failure.Wrap(failure.CodeStorage, "save runtime observations", saveErr))
		}
	}
	return out, err
}

func (c *Configurations) read(ctx context.Context, d device.Device, mode cache.Mode, maxAge time.Duration, annotate func(context.Context, ops.Session, string) (string, error)) (archive.Observation, capture.Capture, error) {
	member, ok := c.Inventory().ByAddr(d.Mgmt)
	if !ok || member.ID != d.ID || member.Platform != d.Platform || member.Labels["view"] != d.Labels["view"] {
		return archive.Observation{}, capture.Capture{}, failure.New(failure.CodeInvalid, "read configuration").Because("member_outside_inventory_view")
	}
	if mode == cache.ModeOffline {
		obs, err := c.offline(ctx, member)
		return obs, capture.Capture{}, err
	}
	var raw capture.Capture
	fetch := func(ctx context.Context) (archive.ReadResult, error) {
		if c.dialer == nil {
			return archive.ReadResult{}, failure.New(failure.CodeInvalid, "read configuration").Because("missing_dialer")
		}
		var result archive.ReadResult
		opErr, closeErr := c.dialer.Open(ctx, member.Clone(), func(ctx context.Context, s ops.Session) error {
			var readErr error
			result, raw, readErr = readSession(ctx, member, s, c.requireIdentity)
			if readErr != nil {
				return readErr
			}
			if annotate != nil {
				result.Text, readErr = annotate(ctx, s, result.Text)
				if failure.Reason(readErr) == "identity_mismatch" {
					result.Identity = cache.IdentityMismatch
					raw = capture.Capture{}
				}
			}
			return readErr
		})
		result.CloseErr = closeErr
		return result, opErr
	}
	if maxAge > 0 {
		obs, err := archive.ObserveWithin(ctx, c.paths.Configurations, member, member.Labels["view"], maxAge, func(ctx context.Context) (archive.Observation, error) {
			return c.offline(ctx, member)
		}, fetch)
		return obs, raw, err
	}
	a, err := archive.Open(c.paths.Configurations)
	if err != nil {
		return archive.Observation{}, capture.Capture{}, err
	}
	observe := a.ObserveSession
	if c.requireIdentity {
		observe = a.ObserveVerified
	}
	obs, err := observe(ctx, member, member.Labels["view"], mode, c.ttl, fetch)
	return obs, raw, err
}

// ReadVerified reads one standalone session with the same configuration
// and identity requirements as a managed acquisition. It performs no writes.
func ReadVerified(ctx context.Context, d device.Device, s ops.Session) (archive.ReadResult, error) {
	result, _, err := ReadVerifiedCapture(ctx, d, s)
	return result, err
}

// ReadVerifiedCapture follows the same checks as ReadVerified and also returns
// the originating command evidence. Both results refer to a single session read.
func ReadVerifiedCapture(ctx context.Context, d device.Device, s ops.Session) (archive.ReadResult, capture.Capture, error) {
	return readSession(ctx, d, s, true)
}

func readSession(ctx context.Context, d device.Device, s ops.Session, required bool) (archive.ReadResult, capture.Capture, error) {
	text, raw, err := ops.CaptureConfigFor(ctx, d, s)
	r := archive.ReadResult{Text: text, ObservedAt: raw.RecordedAt()}
	if raw.Empty() {
		reporter, ok := s.(ops.IdentityReporter)
		if failure.Reason(err) == "capture_identity_mismatch" || ok && reporter.Identity() == cache.IdentityMismatch {
			r.Identity = cache.IdentityMismatch
		}
		return r, raw, err
	}
	r.Identity, r.CollectionID = cache.IdentityMatched, raw.Outputs[0].CollectionID
	for _, o := range raw.Outputs {
		if o.Identity == cache.IdentityMismatch {
			r.Identity, r.Text = cache.IdentityMismatch, ""
			return r, capture.Capture{}, errors.Join(failure.New(failure.CodeDrifted, "read configuration").Because("identity_mismatch"), err)
		}
		if o.Identity != cache.IdentityMatched || o.CollectionID == "" || o.CollectionID != r.CollectionID {
			r.Identity = cache.IdentityUnavailable
		}
	}
	if required && r.Identity != cache.IdentityMatched {
		r.Text = ""
		return r, capture.Capture{}, errors.Join(err, failure.New(failure.CodeIncomplete, "read configuration").Because("identity_unavailable"))
	}
	return r, raw, err
}

// Read both generations during transition. A newer legacy observation or attempt
// can be the result of a specialized read after the last environment collection.
func (c *Configurations) offline(ctx context.Context, d device.Device) (archive.Observation, error) {
	if c.ttl <= 0 || d.Platform == "" {
		return archive.Observation{}, errors.New("invalid configuration observation request")
	}
	var stored archive.Observation
	if c.database != "" {
		var err error
		stored, err = environment.Configuration(ctx, c.database, d)
		if err != nil && !errors.Is(err, archive.ErrNotFound) {
			return archive.Observation{}, err
		}
	}
	previous, err := c.legacyObservation(ctx, d)
	if err != nil && !errors.Is(err, archive.ErrNotFound) {
		return archive.Observation{}, err
	}
	return selectConfiguration(stored, previous, time.Now())
}

// Compare physical evidence before timestamps. An import has its own pinned
// snapshot, but its file time cannot displace an observation from a session.
func selectConfiguration(stored, previous archive.Observation, now time.Time) (archive.Observation, error) {
	attempt := previous.Attempt
	if s := stored.Attempt; s != nil && (attempt == nil || !attempt.Failed() || s.LastAttempt.After(attempt.LastAttempt)) {
		// The environment only supplies failures. A later unverified legacy
		// success is not sufficient to supersede one.
		attempt = s
	}
	if !stored.Cached && !previous.Cached {
		return archive.Observation{Attempt: attempt}, archive.ErrNotFound
	}
	if stored.Cached && previous.Cached && previous.RecordedAt.Equal(stored.RecordedAt) && previous.Digest != stored.Digest {
		return archive.Observation{Attempt: attempt}, failure.New(failure.CodeStorage, "read configuration").Because("conflicting_observations")
	}
	selected, verified := stored, stored.HasVerifiedObservation(now)
	legacyVerified := previous.HasVerifiedObservation(now)
	if !stored.Cached || legacyVerified && !verified || legacyVerified == verified && previous.RecordedAt.After(stored.RecordedAt) {
		selected, verified = previous, legacyVerified
	}
	if verified && attempt != nil && attempt.LastAttempt.Before(selected.RecordedAt) {
		attempt = nil
	}
	selected.Attempt = attempt
	return selected, nil
}

func (c *Configurations) legacyObservation(ctx context.Context, d device.Device) (archive.Observation, error) {
	a, err := archive.OpenExisting(c.paths.Configurations)
	if errors.Is(err, fs.ErrNotExist) {
		return archive.Observation{}, archive.ErrNotFound
	}
	if err != nil {
		return archive.Observation{}, err
	}
	return a.ObserveSession(ctx, d, d.Labels["view"], cache.ModeOffline, c.ttl, nil)
}
