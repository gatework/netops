package collection

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/gatework/netops/bootstrap"
	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/inventory"
	"github.com/gatework/netops/ops"
	"github.com/gatework/netops/store/archive"
	"github.com/gatework/netops/store/environment"
	"github.com/gatework/netops/store/snapshot"
)

// Configurations reads verified running configurations using one network profile.
// Use OpenConfigurations to load an inventory. The zero value rejects every read.
type Configurations struct {
	inventory *device.Inventory
	dialer    ops.Dialer
	cacheDir  string
	database  string
	ttl       time.Duration
}

// OpenConfigurations loads the inventory and resolves local storage paths.
// Only a live read or an automatic refresh opens a session. A nil dialer
// permits offline reads and cache hits only.
func OpenConfigurations(ctx context.Context, env bootstrap.Env, profile bootstrap.Environment, dialer ops.Dialer) (*Configurations, error) {
	inv, err := inventory.ReadFile(ctx, profile.Inventory)
	if err != nil {
		return nil, err
	}
	var db string
	if root := env.DataRoot(); root != "" {
		db, err = environment.Path(root, env.EnvironmentName(&profile))
		if err != nil {
			return nil, err
		}
	}
	return &Configurations{
		inventory: inv,
		dialer:    dialer,
		cacheDir:  profile.CacheDir,
		database:  db,
		ttl:       profile.ConfigTTL,
	}, nil
}

// Inventory returns the shared read-only inventory selected at open time.
func (c *Configurations) Inventory() *device.Inventory {
	if c == nil {
		return nil
	}
	return c.inventory
}

// Read resolves one inventory member under the selected policy.
func (c *Configurations) Read(ctx context.Context, d device.Device, mode cache.Mode) (archive.Observation, error) {
	obs, _, err := c.read(ctx, d, mode, nil)
	return obs, err
}

// ReadAnnotated reads live and lets annotate add same-session evidence to
// the verified text before archival. An annotation error invalidates this
// observation. The callback must not retain the session.
func (c *Configurations) ReadAnnotated(ctx context.Context, d device.Device, annotate func(context.Context, ops.Session, string) (string, error)) (archive.Observation, error) {
	obs, _, err := c.read(ctx, d, cache.ModeLive, annotate)
	return obs, err
}

// Collect reads live and runs optional dependent probes on the same session.
// A probe failure leaves the verified configuration usable. Command evidence
// includes partial responses on failure. The probe must not retain the session.
func (c *Configurations) Collect(ctx context.Context, d device.Device, probe func(context.Context, ops.Session, string) (capture.Capture, error)) (capture.Capture, error) {
	d = d.Clone()
	var rest capture.Capture
	var probeErr error
	_, out, err := c.read(ctx, d, cache.ModeLive, func(ctx context.Context, s ops.Session, text string) (string, error) {
		if probe != nil {
			rest, probeErr = probe(ctx, s, text)
			rest, probeErr = bindCapture(d, rest, probeErr)
		}
		return text, nil
	})
	out.Outputs = append(out.Outputs, rest.Outputs...)
	err = errors.Join(err, probeErr)
	if len(out.Outputs) > 0 {
		persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		raw, saveErr := snapshot.OpenDevice(c.cacheDir, d)
		if saveErr == nil {
			saveErr = raw.MergeCommands(persist, out)
		}
		if saveErr != nil {
			err = errors.Join(err, failure.Wrap(failure.CodeStorage, "save runtime observations", saveErr))
		}
	}
	return out, err
}

func (c *Configurations) read(ctx context.Context, d device.Device, mode cache.Mode, annotate func(context.Context, ops.Session, string) (string, error)) (archive.Observation, capture.Capture, error) {
	member, ok := c.Inventory().ByAddr(d.Mgmt)
	if !ok || member.ID != d.ID || member.Platform != d.Platform || member.Labels["view"] != d.Labels["view"] {
		return archive.Observation{}, capture.Capture{}, failure.New(failure.CodeInvalid, "read configuration").Because("member_outside_inventory_view")
	}
	if mode == cache.ModeOffline {
		obs, err := c.offline(ctx, member)
		return obs, capture.Capture{}, err
	}
	a, err := archive.Open(filepath.Join(c.cacheDir, "configurations"))
	if err != nil {
		return archive.Observation{}, capture.Capture{}, err
	}
	var raw capture.Capture
	obs, err := a.ObserveSession(ctx, member, member.Labels["view"], mode, c.ttl, func(ctx context.Context) (archive.ReadResult, error) {
		if c.dialer == nil {
			return archive.ReadResult{}, failure.New(failure.CodeInvalid, "read configuration").Because("missing_dialer")
		}
		var result archive.ReadResult
		opErr, closeErr := c.dialer.Open(ctx, member.Clone(), func(ctx context.Context, s ops.Session) error {
			var readErr error
			result.Text, raw, readErr = ops.CaptureConfig(ctx, s)
			raw, readErr = bindCapture(member, raw, readErr)
			if readErr != nil {
				return readErr
			}
			result.ObservedAt = raw.RecordedAt()
			if annotate != nil {
				result.Text, readErr = annotate(ctx, s, result.Text)
			}
			return readErr
		})
		result.CloseErr = closeErr
		return result, opErr
	})
	return obs, raw, err
}

// bindCapture accepts legacy responses without a device key, but discards
// evidence attributed to another device or view, including partial responses.
func bindCapture(d device.Device, raw capture.Capture, err error) (capture.Capture, error) {
	if (raw.Host.IsValid() && raw.Host.Unmap() != d.Mgmt.Unmap()) ||
		(raw.DeviceKey != "" && raw.DeviceKey != cache.DeviceKey(d, d.Labels["view"])) {
		mismatch := failure.New(failure.CodeProtocol, "read configuration evidence").Because("capture_identity_mismatch")
		return capture.Capture{}, errors.Join(err, mismatch)
	}
	if err == nil || !raw.Empty() {
		raw.Host = d.Mgmt.Unmap()
	}
	return raw, err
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
	if stored.Cached && !previous.RecordedAt.After(stored.RecordedAt) {
		stored.Attempt = previous.Attempt
		return stored, nil
	}
	return previous, err
}

func (c *Configurations) legacyObservation(ctx context.Context, d device.Device) (archive.Observation, error) {
	a, err := archive.OpenExisting(filepath.Join(c.cacheDir, "configurations"))
	if errors.Is(err, fs.ErrNotExist) {
		return archive.Observation{}, archive.ErrNotFound
	}
	if err != nil {
		return archive.Observation{}, err
	}
	return a.ObserveSession(ctx, d, d.Labels["view"], cache.ModeOffline, c.ttl, nil)
}
