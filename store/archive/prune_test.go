package archive_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"
)

func TestArchive_PruneValidatesEveryReferenceBeforeDeleting(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"bad JSON", "missing index", "wrong identity", "bad size", "corrupt object", "trailing JSON"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			root, a, _ := sessionArchive(t)
			ctx := t.Context()
			first, err := a.Put(ctx, backup("one", day))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.Put(ctx, backup("two", day.Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
			other := backup("three", day)
			other.Device = "sw2"
			latest, err := a.Put(ctx, other)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "devices", store.Name(other.Device), "index.json")
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "bad JSON":
				err = os.WriteFile(path, []byte("{"), 0600)
			case "missing index":
				err = os.Remove(path)
			case "trailing JSON":
				err = os.WriteFile(path, append(saved, []byte("{}")...), 0600)
			case "corrupt object":
				digest := string(latest.Version.Digest)
				err = os.WriteFile(filepath.Join(root, "objects", digest[:2], digest), []byte("other"), 0600)
			default:
				var idx struct {
					Schema   int              `json:"schema"`
					Checked  time.Time        `json:"checked"`
					Device   string           `json:"device"`
					Versions []config.Version `json:"versions"`
				}
				s, err := store.OpenExisting(filepath.Dir(path))
				if err != nil {
					t.Fatal(err)
				}
				if err := s.ReadJSON(ctx, "index.json", 0, &idx); err != nil {
					t.Fatal(err)
				}
				if fault == "wrong identity" {
					idx.Device = "sw1"
				} else {
					idx.Versions[0].Bytes++
				}
				if _, err := s.WriteJSON(ctx, "index.json", idx); err != nil {
					t.Fatal(err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if n, err := a.Prune(ctx, archive.Retention{}, day.Add(24*time.Hour)); err == nil || n != 0 {
				t.Fatalf("prune accepted %s, dropped=%d err=%v", fault, n, err)
			}
			if _, err := a.Seq(ctx, "sw1", 1); err != nil {
				t.Fatal("pruned a version before validation", err)
			}
			if _, err := a.Get(ctx, first.Version); err != nil {
				t.Fatal("lost unrelated configuration", err)
			}
			if err := os.WriteFile(path, saved, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Get(ctx, latest.Version); fault != "corrupt object" && err != nil {
				t.Fatal("lost recoverable configuration", err)
			}
		})
	}
}

func TestArchive_PruneDuringRefresh(t *testing.T) {
	t.Parallel()
	root, a, d := sessionArchive(t)
	other, err := archive.OpenExisting(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	key := store.DeviceKey(d, "")
	_, err = a.Observe(ctx, d, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { return "", context.Canceled })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n, err := other.Prune(ctx, archive.Retention{}, time.Now()); n != 0 || err != nil {
		t.Fatalf("prune failed attempt: %d %v", n, err)
	}
	if head, st, err := a.Status(ctx, key); err != nil || head != nil || st == nil || !st.Failed() {
		t.Fatalf("lost failure %v %v %v", head, st, err)
	}
	for _, body := range []string{"first", "second"} {
		if _, err := a.Observe(ctx, d, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { return body, nil }); err != nil {
			t.Fatal(err)
		}
	}
	_, err = a.Observe(ctx, d, "", cache.ModeLive, time.Hour, func(ctx context.Context) (string, error) {
		bounded, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if n, err := other.Prune(bounded, archive.Retention{}, time.Now()); n != 1 || err != nil {
			t.Fatalf("prune during network read dropped %d: %v", n, err)
		}
		return "third", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	versions, err := a.Versions(ctx, key)
	if err != nil || len(versions) != 2 || versions[0].Seq != 2 || versions[1].Seq != 3 {
		t.Fatalf("stale index republished: %+v, %v", versions, err)
	}
	for _, v := range versions {
		if _, err := a.Get(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
}
