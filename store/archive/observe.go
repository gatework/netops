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

func (o Observation) fresh(ttl time.Duration) bool {
	age := time.Since(o.RecordedAt)
	return o.Cached && age >= 0 && age <= ttl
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
	if mode != cache.ModeLive {
		obs, err := a.observation(ctx, key, mode == cache.ModeAuto)
		if err != nil || mode == cache.ModeOffline || obs.fresh(ttl) {
			return obs, err
		}
	}
	lock, err := a.st.Lock(ctx, "observe/"+key, lockWait)
	if err != nil {
		return Observation{}, err
	}
	defer lock.Close()
	var old Observation
	if mode != cache.ModeLive {
		old, err = a.observation(ctx, key, true)
		if err != nil {
			return Observation{}, err
		}
		if old.fresh(ttl) {
			return old, nil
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

// observation reads the digest and its observation time from the same
// committed index. Network refreshes publish a new index only after capture.
func (a *Archive) observation(ctx context.Context, key string, allowMissing bool) (Observation, error) {
	idx, err := a.index(ctx, key)
	if allowMissing && errors.Is(err, ErrNotFound) {
		return Observation{}, nil
	}
	if err != nil {
		return Observation{}, err
	}
	if len(idx.Versions) == 0 {
		if allowMissing {
			return Observation{}, nil
		}
		return Observation{}, fmt.Errorf("%w: %s has no versions", ErrNotFound, key)
	}
	v := idx.Versions[len(idx.Versions)-1]
	text, err := a.Get(ctx, v)
	if err != nil {
		return Observation{}, err
	}
	return Observation{Text: text, Digest: v.Digest, RecordedAt: idx.Checked, Cached: true}, nil
}
