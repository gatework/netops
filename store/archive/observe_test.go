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
