package store_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/backup"
)

func TestCollectionPublicationAndReplay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := time.Now()
	latest := store.LatestDir(dir)
	newBatch := func(body string) *store.CollectionBatch {
		t.Helper()
		b, err := store.NewCollectionBatch(dir, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Write(t.Context(), "sw-192.0.2.1.txt", []byte(body)); err != nil {
			t.Fatal(err)
		}
		return b
	}
	publish := func(b *store.CollectionBatch, want string) {
		t.Helper()
		if path, err := b.Publish(t.Context()); err != nil || path != want {
			t.Fatalf("Publish = %q, %v; want %q", path, err, want)
		}
	}
	first := newBatch("first")
	if _, err := os.Lstat(latest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("in-progress batch visible: %v", err)
	}
	publish(first, latest)
	reader, err := backup.Open(t.Context(), latest)
	if err != nil {
		t.Fatal(err)
	}
	second, third := newBatch("second"), newBatch("third")
	publish(third, latest)
	publish(second, "")
	publish(third, latest)
	cancelled := newBatch("cancelled")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := cancelled.Publish(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got, err := os.Readlink(latest); err != nil || got != filepath.Base(third.Root()) {
		t.Fatalf("latest = %q, %v", got, err)
	}
	body, _, ok, err := reader.Read(t.Context(), netip.MustParseAddr("192.0.2.1"), 1024)
	if err != nil || !ok || body != "first" {
		t.Fatalf("old reader = %q, %v, %v", body, ok, err)
	}
}

func TestCollectionPreservesExistingLatestFile(t *testing.T) {
	dir := t.TempDir()
	latest := store.LatestDir(dir)
	if err := os.WriteFile(latest, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := store.NewCollectionBatch(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Publish(t.Context()); err == nil {
		t.Fatal("published over a regular file")
	}
	if b, err := os.ReadFile(latest); err != nil || string(b) != "mine" {
		t.Fatal("lost existing file")
	}
}
