package inventory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type cursorRows func(context.Context) ([]Row, error)

func (cursorRows) Identity() string                          { return "zero-row-cursor" }
func (cursorRows) Limits() Limits                            { return Limits{}.normalize() }
func (f cursorRows) Rows(ctx context.Context) ([]Row, error) { return f(ctx) }

func TestCacheRejectsPermanentErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		cause   error
		allowed bool
	}{
		{"sql_permission", &pgconn.PgError{Code: "42501"}, false},
		{"sql_auth", &pgconn.PgError{Code: "28P01"}, false},
		{"sql_unavailable", &pgconn.PgError{Code: "57P03"}, true},
		{"refused", syscall.ECONNREFUSED, true},
		{"timeout", context.DeadlineExceeded, true},
		{"cancelled", context.Canceled, false},
		{"unclassified", errors.New("connection refused"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if transient(sourceError("connection_failed", tc.cause)) != tc.allowed {
				t.Fatalf("wrong fallback decision for %s", tc.name)
			}
		})
	}
}

func TestCacheEmptyCursorAndInterruptedPublication(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "cache")
	at := time.Now().UTC()
	c := cache{dir: dir, source: cursorRows(func(_ context.Context) ([]Row, error) { return nil, nil }), now: func() time.Time { return at }, ttl: time.Minute}
	first, err := c.fetch(t.Context(), CacheRefresh)
	if err != nil || first.WriteErr != nil || first.Rows == nil {
		t.Fatal(err, first)
	}
	at = at.Add(time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.source = cursorRows(func(_ context.Context) ([]Row, error) { cancel(); return []Row{{IP: "192.0.2.2"}}, nil })
	if _, err := c.fetch(ctx, CacheRefresh); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	c.source = cursorRows(func(_ context.Context) ([]Row, error) {
		if err := os.Rename(dir, dir+".old"); err != nil {
			return nil, err
		}
		return []Row{{IP: "192.0.2.3"}}, nil
	})
	write, err := c.fetch(t.Context(), CacheRefresh)
	if err != nil || write.WriteErr == nil {
		t.Fatalf("write failure missing: %v %+v", err, write)
	}
	if err := os.Rename(dir+".old", dir); err != nil {
		t.Fatal(err)
	}
	current, err := c.fetch(t.Context(), CacheOnly)
	if err != nil || !current.FetchedAt.Equal(first.FetchedAt) || current.Status != CacheStale || current.Rows == nil || len(current.Rows) > 0 {
		t.Fatalf("previous entry changed %v %+v", err, current)
	}
}

func TestCacheRejectsMissingRowIdentity(t *testing.T) {
	t.Parallel()
	c := cache{source: cursorRows(nil), now: time.Now}
	path := filepath.Join(t.TempDir(), "inventory.json")
	for _, row := range []string{"null", "{}", `{"ip":" "}`} {
		data := fmt.Appendf(nil, `{"schema":%d,"identity":%q,"fetched_at":"2000-01-01T00:00:00Z","rows":[%s]}`, cacheSchema, c.source.Identity(), row)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.read(t.Context(), path); !errors.Is(err, ErrCacheCorrupt) {
			t.Errorf("row %s: %v", row, err)
		}
	}
}
