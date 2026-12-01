package archive

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/config"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/store"
)

// Observation identifies the bytes a configuration read actually used.
type Observation struct {
	Text         string          `json:"-"`
	Digest       evidence.Digest `json:"digest"`
	RecordedAt   time.Time       `json:"recorded_at"`
	Cached       bool            `json:"cached"`
	RefreshError error           `json:"-"`
}

// Observe reads a running configuration in an environment-specific archive.
// An auto read serializes refreshes of the same identity across processes.
func (a *Archive) Observe(ctx context.Context, d device.Device, scope string, mode cache.Mode, ttl time.Duration, fetch func(context.Context) (string, error)) (Observation, error) {
	d = d.Normalize()
	if err := d.Validate(); err != nil {
		return Observation{}, err
	}
	if !mode.Valid() || ttl <= 0 || d.Platform == "" {
		return Observation{}, fmt.Errorf("archive: invalid configuration observation request")
	}
	key := store.DeviceKey(d, scope)
	lock, err := a.st.Lock(ctx, "observe/"+key, lockWait)
	if err != nil {
		return Observation{}, err
	}
	defer lock.Close()
	var old Observation
	if mode != cache.ModeLive {
		v, err := a.Latest(ctx, key)
		switch {
		case err == nil:
			text, err := a.Get(ctx, v)
			if err != nil {
				return old, err
			}
			at, err := a.Checked(ctx, key)
			if err != nil {
				return old, err
			}
			old = Observation{Text: text, Digest: v.Digest, RecordedAt: at, Cached: true}
			age := time.Since(at)
			if mode == cache.ModeOffline || (age >= 0 && age <= ttl) {
				return old, nil
			}
		case !errors.Is(err, ErrNotFound) || mode == cache.ModeOffline:
			return old, err
		}
	}
	if fetch == nil {
		return Observation{}, fmt.Errorf("archive: live configuration reader required")
	}
	text, err := fetch(ctx)
	if ctx.Err() != nil {
		return Observation{}, ctx.Err()
	}
	if err != nil {
		if mode == cache.ModeAuto && old.Cached {
			old.RefreshError = err
			return old, nil
		}
		return Observation{}, err
	}
	if text == "" {
		return Observation{}, fmt.Errorf("archive: empty running configuration")
	}
	at := time.Now().UTC()
	digest := evidence.DigestString(text)
	_, err = a.Put(ctx, config.Backup{Device: key, Text: text, Normalized: digest, At: at, Source: "live"})
	return Observation{Text: text, Digest: digest, RecordedAt: at}, err
}
