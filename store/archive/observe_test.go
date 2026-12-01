package archive_test

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/store/archive"
)

func TestObserveEnvironmentIsolation(t *testing.T) {
	root := t.TempDir()
	dev := device.Device{Mgmt: netip.MustParseAddr("192.0.2.10"), Platform: "cisco_nxos"}
	for _, name := range []string{"campus", "lab"} {
		a, err := archive.Open(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Observe(t.Context(), dev, "", cache.ModeOffline, time.Hour, nil); !errors.Is(err, archive.ErrNotFound) {
			t.Fatal(err)
		}
		_, err = a.Observe(t.Context(), dev, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { return name, nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"campus", "lab"} {
		a, err := archive.Open(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		seen, err := a.Observe(t.Context(), dev, "", cache.ModeOffline, time.Hour, nil)
		if err != nil || !seen.Cached || seen.Text != name {
			t.Fatalf("%s: %+v %v", name, seen, err)
		}
	}
}

func TestCachedReadDuringLiveRefresh(t *testing.T) {
	a, err := archive.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := device.Device{Mgmt: netip.MustParseAddr("192.0.2.8"), Platform: "cisco_nxos"}
	old, err := a.Observe(t.Context(), d, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { return "first", nil })
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := a.Observe(t.Context(), d, "", cache.ModeLive, time.Hour, func(context.Context) (string, error) { close(started); <-release; return "second", nil })
		done <- err
	}()
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-started:
	case err := <-done:
		done <- err
		t.Fatalf("refresh failed before fetch: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for _, mode := range []cache.Mode{cache.ModeOffline, cache.ModeAuto} {
		got, err := a.Observe(ctx, d, "", mode, time.Hour, nil)
		if err != nil || !got.Cached || got.Digest != old.Digest || got.Text != old.Text || !got.RecordedAt.Equal(old.RecordedAt) {
			t.Fatalf("%s read during refresh: %+v %v", mode, got, err)
		}
	}
}
