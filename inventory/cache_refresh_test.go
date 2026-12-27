package inventory_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/netops/v2/inventory"
)

func TestRefreshInvalidPagePreservesLastCompleteInventory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		fallback bool
	}{
		{"partial_content", 206, "[]", false}, {"unauthorized", 401, "", false}, {"forbidden", 403, "", false}, {"gateway", 503, "", true},
		{"unexpected_no_content", 204, "", false}, {"blank", 200, "  ", false}, {"null", 200, "null", false},
		{"empty_object", 200, "{}", false}, {"truncated", 200, "[{", false}, {"duplicate", 200, `[{"ip":"192.0.2.1"}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var refresh atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("offset") == "0" {
					end := 2
					if refresh.Load() {
						end = 1
					}
					_ = json.NewEncoder(w).Encode(rows[:end])
					return
				}
				if !refresh.Load() {
					_, _ = fmt.Fprint(w, "[]")
					return
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			now := time.Now().UTC()
			n := source(srv.URL, t.TempDir(), inventory.CachePrefer, func() time.Time { return now })
			original, first, err := n.Devices(t.Context())
			if err != nil || len(original) != 2 || first.WriteErr != nil {
				t.Fatalf("prime %v %+v", err, first)
			}
			refresh.Store(true)
			now = now.Add(75 * time.Hour)
			ds, rep, err := n.Devices(t.Context())
			if tc.fallback {
				if err != nil || !rep.Stale || rep.RefreshErr == nil || len(ds) != len(original) {
					t.Fatalf("fallback %v %+v", err, rep)
				}
			} else if !errors.Is(err, inventory.ErrSource) || len(ds) > 0 {
				t.Fatalf("accepted invalid response: %v %+v", err, rep)
			}
			n.Config.CacheMode = "only"
			ds, rep, err = n.Devices(t.Context())
			if err != nil || len(ds) != len(original) || !rep.FetchedAt.Equal(first.FetchedAt) {
				t.Fatalf("last generation lost: %v %+v", err, rep)
			}
		})
	}
}

func TestEmptyInventoryRoundTrip(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "[]") }))
	defer srv.Close()
	dir := t.TempDir()
	for _, mode := range []inventory.CacheMode{inventory.CacheRefresh, inventory.CacheOnly} {
		ds, r, err := source(srv.URL, dir, mode, nil).Devices(t.Context())
		if err != nil || r.WriteErr != nil || len(ds) != 0 {
			t.Fatalf("%s empty inventory: %v %+v", mode, err, r)
		}
	}
}
