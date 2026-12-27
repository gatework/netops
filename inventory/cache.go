package inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/gatework/netops/v2/store/disk"
)

// CacheMode selects how the Netdisco source uses its local cache.
type CacheMode string

// Cache modes.
const (
	// CachePrefer uses a fresh entry and otherwise fetches; a failed fetch
	// may reuse history only within an explicit fallback max age.
	CachePrefer CacheMode = "prefer"
	// CacheRefresh always fetches and never substitutes history.
	CacheRefresh CacheMode = "refresh"
	// CacheOnly reads the cache without contacting the source.
	CacheOnly CacheMode = "only"
)

// CacheStatus tells where the rows came from.
type CacheStatus string

// Cache statuses.
const (
	CacheDisabled  CacheStatus = "disabled"
	CacheRefreshed CacheStatus = "refreshed"
	CacheFresh     CacheStatus = "fresh_cache"
	CacheStale     CacheStatus = "stale_cache"
)

// ErrCacheEmpty reports a cache-only read without a valid entry.
var ErrCacheEmpty = errors.New("inventory: no cached inventory; refresh the source first")

// ErrCacheCorrupt means an entry failed validation. Only a live refresh may replace it.
var ErrCacheCorrupt = errors.New("inventory: corrupt cache")

type cacheResult struct {
	Rows      []Row
	Status    CacheStatus
	FetchedAt time.Time
	// RefreshErr is the fetch failure behind a stale result.
	RefreshErr error
	// WriteErr is a failure to persist refreshed rows; the rows are valid.
	WriteErr error
}

type cacheEntry struct {
	Schema    int       `json:"schema"`
	Identity  string    `json:"identity"`
	FetchedAt time.Time `json:"fetched_at"`
	Rows      []Row     `json:"rows"`
}

const cacheSchema = 3

// cache is a private, identity-keyed file cache in front of a fetcher. A
// zero dir disables it.
type cache struct {
	source      fetcher
	dir         string
	ttl         time.Duration
	fallbackAge time.Duration
	now         func() time.Time
}

func (c *cache) fetch(ctx context.Context, mode CacheMode) (cacheResult, error) {
	if err := ctx.Err(); err != nil {
		return cacheResult{}, err
	}
	if c.dir == "" {
		if mode == CacheOnly {
			return cacheResult{}, fmt.Errorf("%w: cache_mode only needs cache_directory", ErrInvalid)
		}
		rows, err := c.source.Rows(ctx)
		return cacheResult{Rows: rows, Status: CacheDisabled}, err
	}
	if mode != CacheOnly {
		if err := disk.PrepareDir(c.dir); err != nil {
			return cacheResult{}, fmt.Errorf("inventory: cache: %w", err)
		}
	}
	path := filepath.Join(c.dir, c.source.Identity()+".json")
	prev, err := c.read(ctx, path)
	if err != nil && !(mode == CacheRefresh && errors.Is(err, ErrCacheCorrupt)) {
		return cacheResult{}, err
	}
	if mode == CacheOnly {
		if prev == nil {
			return cacheResult{}, ErrCacheEmpty
		}
		return c.deliver(prev), nil
	}
	if mode == CachePrefer && prev != nil && c.fresh(prev) {
		return c.deliver(prev), nil
	}
	lock, err := disk.Lock(ctx, path+".lock", 0)
	if err != nil {
		return cacheResult{}, fmt.Errorf("inventory: cache: %w", err)
	}
	defer func() { _ = lock.Close() }()
	// Another process may have refreshed while we waited.
	if mode == CachePrefer {
		prev, err = c.read(ctx, path)
		if err != nil {
			return cacheResult{}, err
		}
	}
	if mode == CachePrefer && prev != nil && c.fresh(prev) {
		return c.deliver(prev), nil
	}
	rows, err := c.source.Rows(ctx)
	if ctx.Err() != nil {
		return cacheResult{}, ctx.Err()
	}
	if err != nil {
		if mode != CachePrefer || prev == nil || c.fallbackAge <= 0 || c.now().Sub(prev.FetchedAt) > c.fallbackAge || !transient(err) {
			return cacheResult{}, err
		}
		r := c.deliver(prev)
		r.Status, r.RefreshErr = CacheStale, err
		return r, nil
	}
	return c.publish(ctx, path, rows)
}

func (c *cache) publish(ctx context.Context, path string, rows []Row) (cacheResult, error) {
	// Both an empty SQL cursor and a first JSON [] page can produce nil.
	// Keep null reserved for missing or corrupt data on disk.
	if rows == nil {
		rows = []Row{}
	}
	e := cacheEntry{Schema: cacheSchema, Identity: c.source.Identity(), FetchedAt: c.now().UTC(), Rows: rows}
	r := cacheResult{Rows: rows, Status: CacheRefreshed, FetchedAt: e.FetchedAt}
	body, err := json.Marshal(e)
	if err == nil {
		_, err = disk.WriteFile(ctx, path, body)
	}
	if ctx.Err() != nil {
		return cacheResult{}, ctx.Err()
	}
	r.WriteErr = err
	return r, nil
}

func (c *cache) fresh(e *cacheEntry) bool { return c.now().Sub(e.FetchedAt) < c.ttl }

func (c *cache) deliver(e *cacheEntry) cacheResult {
	st := CacheStale
	if c.fresh(e) {
		st = CacheFresh
	}
	return cacheResult{Rows: e.Rows, Status: st, FetchedAt: e.FetchedAt}
}

// Only absence is a cache miss. Propagate cancellation and filesystem errors.
func (c *cache) read(ctx context.Context, path string) (*cacheEntry, error) {
	body, _, err := disk.ReadFile(ctx, path, c.source.Limits().MaxBytes*2)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil //nolint:nilnil // A missing cache entry is the only miss.
		}
		return nil, fmt.Errorf("inventory: read cache: %w", err)
	}
	var e cacheEntry
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if !json.RawMessage(body).IsValid() || dec.Decode(&e) != nil || dec.Decode(new(any)) != io.EOF || e.FetchedAt.IsZero() || e.Schema != cacheSchema || e.Identity != c.source.Identity() ||
		e.Rows == nil || e.FetchedAt.After(c.now()) || len(e.Rows) > c.source.Limits().MaxDevices {
		return nil, ErrCacheCorrupt
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, row := range e.Rows {
		if strings.TrimSpace(row.IP) == "" {
			return nil, ErrCacheCorrupt
		}
	}
	return &e, nil
}
