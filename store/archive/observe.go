package archive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store"
)

// Observation identifies the bytes a configuration read actually used.
type Observation struct {
	// Receipt describes the evidence used by this read.
	Receipt *cache.Receipt `json:"receipt,omitempty"`
	// Attempt describes this online attempt even if its write failed. A cache hit reports the latest persisted attempt.
	Attempt      *cache.Status   `json:"attempt,omitempty"`
	Text         string          `json:"-"`
	Digest       evidence.Digest `json:"digest"`
	RecordedAt   time.Time       `json:"recorded_at,omitzero"`
	Cached       bool            `json:"cached"`
	RefreshError error           `json:"-"`
}

func (o Observation) fresh(ttl time.Duration) bool {
	age := time.Since(o.RecordedAt)
	return o.Cached && age >= 0 && age <= ttl
}

// ReadResult carries verified configuration text and the outcome of closing its session.
// A zero ObservedAt uses the time the read completed.
type ReadResult struct {
	Text       string
	ObservedAt time.Time
	CloseErr   error
}

// Observe reads a running configuration in an environment-specific archive.
// An auto read serializes refreshes of the same identity across processes.
func (a *Archive) Observe(ctx context.Context, d device.Device, scope string, mode cache.Mode, ttl time.Duration, fetch func(context.Context) (string, error)) (Observation, error) {
	var read func(context.Context) (ReadResult, error)
	if fetch != nil {
		read = func(ctx context.Context) (ReadResult, error) {
			text, err := fetch(ctx)
			return ReadResult{Text: text}, err
		}
	}
	return a.ObserveSession(ctx, d, scope, mode, ttl, read)
}

// ObserveSession reads a configuration under the selected policy. A fetch error
// invalidates its text. A close or storage failure accompanies the verified
// observation as an error in live mode and as RefreshError in auto mode.
func (a *Archive) ObserveSession(ctx context.Context, d device.Device, scope string, mode cache.Mode, ttl time.Duration, fetch func(context.Context) (ReadResult, error)) (Observation, error) {
	d = d.Normalize()
	if err := d.Validate(); err != nil {
		return Observation{}, err
	}
	if !mode.Valid() || ttl <= 0 || d.Platform == "" {
		return Observation{}, fmt.Errorf("archive: invalid configuration observation request")
	}
	key := store.DeviceKey(d, scope)
	// Persist only fields that participate in the archive key.
	d = device.Device{ID: d.ID, Mgmt: d.Mgmt, Platform: d.Platform}
	if scope != "" {
		d.Labels = map[string]string{"view": scope}
	}
	if mode != cache.ModeLive {
		obs, err := a.observation(ctx, key, d, mode == cache.ModeAuto)
		if err != nil || mode == cache.ModeOffline {
			return obs, err
		}
		if obs.fresh(ttl) {
			obs.Receipt = configReceipt(d, cache.SourceReused, obs.RecordedAt, nil)
			return obs, nil
		}
	}
	lock, err := a.st.Lock(ctx, "archive/"+key, lockWait)
	if err != nil {
		return Observation{}, err
	}
	defer lock.Close()
	idx, err := a.index(ctx, key)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Observation{}, err
	}
	var old Observation
	if mode == cache.ModeAuto && len(idx.Versions) > 0 {
		old, err = a.readObservation(ctx, idx, d, true)
		if err != nil {
			return Observation{}, err
		}
		if old.fresh(ttl) {
			old.Receipt = configReceipt(d, cache.SourceReused, old.RecordedAt, nil)
			return old, nil
		}
	}
	if fetch == nil {
		return Observation{}, fmt.Errorf("archive: live configuration reader required")
	}
	if err := ctx.Err(); err != nil {
		return Observation{}, err
	}
	obs, err := a.refresh(ctx, d, idx, fetch)
	return obs.finish(ctx, mode, old, err)
}

// refresh commits the version and receipt under the caller's archive lock.
func (a *Archive) refresh(ctx context.Context, d device.Device, idx index, fetch func(context.Context) (ReadResult, error)) (Observation, error) {
	result, opErr := fetch(ctx)
	at := time.Now().UTC()
	if ctxErr := ctx.Err(); ctxErr != nil && (opErr != nil || result.CloseErr == nil) {
		opErr = ctxErr
	}
	var obs Observation
	if opErr == nil {
		obs, opErr = result.observation(at)
	}
	closeErr := readFailure("configuration close", result.CloseErr)
	err := errors.Join(readFailure("configuration refresh", opErr), closeErr)
	source := cache.SourceUnavailable
	if opErr == nil {
		source = cache.SourceCollected
	}
	receipt := configReceipt(d, source, obs.RecordedAt, err)
	receipt.CloseFailure = failure.Primary(closeErr)
	obs.Receipt = receipt
	// Even a cancelled fetch records its failed attempt. Pruning may have
	// removed old versions while the session was open, so reload under lock.
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockWait)
	defer cancel()
	publication, storeErr := a.st.LockShared(persist, archiveLock, lockWait)
	if storeErr == nil {
		defer publication.Close()
		var current index
		current, storeErr = a.index(persist, idx.Device)
		if storeErr == nil || errors.Is(storeErr, ErrNotFound) {
			return a.saveRefresh(ctx, persist, obs, current, at, err)
		}
	}
	err = errors.Join(err, failure.Wrap(failure.CodeStorage, "archive refresh", storeErr))
	receipt.Stored, receipt.StorageFailure, receipt.Failure = false, failure.CodeStorage, failure.Primary(err)
	obs.Attempt = refreshStatus(idx, at, err, receipt)
	return obs, err
}

func (a *Archive) saveRefresh(ctx, persist context.Context, obs Observation, idx index, at time.Time, err error) (Observation, error) {
	receipt := obs.Receipt
	if receipt.Source == cache.SourceCollected {
		pending := idx
		pending.Attempt = refreshStatus(idx, at, err, receipt)
		b := config.Backup{Device: idx.Device, Text: obs.Text, Normalized: obs.Digest, At: obs.RecordedAt, Source: "live"}
		_, storeErr := a.putLocked(ctx, b, pending, obs.Digest)
		if storeErr == nil {
			obs.Attempt = pending.Attempt
			return obs, err
		}
		err = errors.Join(err, failure.Wrap(failure.CodeStorage, "archive", storeErr))
		receipt.Stored = false
		receipt.StorageFailure = failure.CodeStorage
		receipt.Failure = failure.Primary(err)
	}
	idx.Attempt = refreshStatus(idx, at, err, receipt)
	if writeErr := a.writeIndex(persist, idx); writeErr != nil {
		err = errors.Join(err, failure.Wrap(failure.CodeStorage, "archive refresh receipt", writeErr))
		receipt.StorageFailure = failure.CodeStorage
	}
	obs.Attempt = idx.Attempt
	return obs, err
}

func (o Observation) finish(ctx context.Context, mode cache.Mode, old Observation, err error) (Observation, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(err, ctxErr) {
			return o, err
		}
		return o, errors.Join(ctxErr, err)
	}
	if mode == cache.ModeLive {
		return o, err
	}
	if o.Text == "" && old.Cached && !failure.Cancelled(err) {
		old.Attempt = o.Attempt
		old.Receipt = configReceipt(o.Receipt.Device, cache.SourceFallback, old.RecordedAt, err)
		old.Receipt.CloseFailure, old.Receipt.StorageFailure = o.Receipt.CloseFailure, o.Receipt.StorageFailure
		o = old
	}
	if o.Text != "" {
		o.RefreshError = err
		return o, nil
	}
	return o, err
}

func (r ReadResult) observation(now time.Time) (Observation, error) {
	if len(r.Text) > MaxConfig {
		return Observation{}, failure.New(failure.CodeLimit, "running configuration too large")
	}
	if strings.TrimSpace(r.Text) == "" {
		return Observation{}, failure.New(failure.CodeIncomplete, "empty running configuration")
	}
	if r.ObservedAt.IsZero() {
		r.ObservedAt = now
	} else if r.ObservedAt.After(now) {
		return Observation{}, failure.New(failure.CodeInvalid, "future configuration observation")
	}
	return Observation{Text: r.Text, Digest: evidence.DigestString(r.Text), RecordedAt: r.ObservedAt.UTC()}, nil
}

func readFailure(op string, err error) error {
	if err == nil {
		return nil
	}
	code := failure.Primary(err)
	if failure.Cancelled(err) {
		code = failure.CodeCancelled
	} else if !code.Valid() {
		code = failure.CodeInternal
	}
	return failure.Wrap(code, op, err)
}

func refreshStatus(idx index, at time.Time, err error, receipt *cache.Receipt) *cache.Status {
	var status cache.Status
	if idx.Attempt != nil {
		status = *idx.Attempt
	}
	status = status.Attempted(at, err)
	status.Receipt = receipt
	return &status
}

func configReceipt(d device.Device, source cache.Source, observed time.Time, err error) *cache.Receipt {
	completeness := evidence.StatusComplete
	if source == cache.SourceUnavailable {
		completeness = evidence.StatusFailed
	}
	return &cache.Receipt{
		Device: d,
		Source: source, Stored: !observed.IsZero(), Failure: failure.Primary(err),
		Dimensions: []cache.DimensionReceipt{{Dimension: "configuration", Status: completeness, Source: source, ObservedAt: observed}},
	}
}

func (a *Archive) observation(ctx context.Context, key string, d device.Device, allowMissing bool) (Observation, error) {
	idx, err := a.index(ctx, key)
	if allowMissing && errors.Is(err, ErrNotFound) {
		return Observation{}, nil
	}
	if err != nil {
		return Observation{}, err
	}
	if len(idx.Versions) == 0 {
		obs := Observation{Attempt: idx.Attempt}
		if allowMissing {
			return obs, nil
		}
		return obs, ErrNotFound
	}
	return a.readObservation(ctx, idx, d, allowMissing)
}

func (a *Archive) readObservation(ctx context.Context, idx index, d device.Device, auto bool) (Observation, error) {
	v := idx.Versions[len(idx.Versions)-1]
	if auto && (v.At.IsZero() || idx.Checked.IsZero() || v.At.After(idx.Checked) || idx.Checked.After(time.Now())) {
		return Observation{Attempt: idx.Attempt}, nil
	}
	text, err := a.Get(ctx, v)
	if err != nil {
		return Observation{}, err
	}
	if auto && strings.TrimSpace(text) == "" {
		return Observation{Attempt: idx.Attempt}, nil
	}
	return Observation{Text: text, Digest: v.Digest, RecordedAt: idx.Checked, Cached: true, Receipt: configReceipt(d, cache.SourceStored, idx.Checked, nil), Attempt: idx.Attempt}, nil
}
