package snapshot_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestDiscoverRequiresUniqueReceiptIdentity(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if inv, err := snapshot.Discover(t.Context(), root); err != nil || inv.Len() != 0 {
		t.Fatalf("missing runtime: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "runtime")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read-only discovery created a cache")
	}
	legacy, err := snapshot.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	d := device.Device{ID: "one", Mgmt: host, Platform: "ios", Labels: map[string]string{"view": "blue"}}
	rc := cache.Status{LastAttempt: t0, Failure: failure.CodeTimeout, Receipt: &cache.Receipt{Device: d, Failure: failure.CodeTimeout}}
	if err := legacy.SetStatus(t.Context(), host, rc); err != nil {
		t.Fatal(err)
	}
	if inv, err := snapshot.Discover(t.Context(), root); err != nil || inv.Len() != 0 {
		t.Fatalf("IP-only receipt accepted: %v", err)
	}
	for _, view := range []string{"blue", "red"} {
		d.Labels["view"] = view
		st, err := snapshot.OpenDevice(root, d)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetStatus(t.Context(), host, rc); err != nil {
			t.Fatal(err)
		}
		inv, err := snapshot.Discover(t.Context(), root)
		if view == "blue" {
			if err != nil || inv.Len() != 1 || inv.All()[0].Labels["view"] != "blue" {
				t.Fatalf("status-only device missing: %v", err)
			}
		} else if inv != nil || !errors.Is(err, snapshot.ErrCorrupt) {
			t.Fatalf("ambiguous identities silently merged: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := snapshot.Discover(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation lost")
	}
}

func TestDiscoveryRejectsReassignedReceiptAndPrompt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	blue := device.Device{ID: "one", Mgmt: host, Platform: "ios", Labels: map[string]string{"view": "blue"}}
	red := blue.Clone()
	red.Labels["view"] = "red"
	st, err := snapshot.OpenDevice(root, blue)
	if err != nil {
		t.Fatal(err)
	}
	c := capture.Capture{Host: host, Prompt: "blue#", Outputs: []capture.Output{{Command: "show", Raw: "ok", RecordedAt: t0}}}
	if err := st.Save(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if got, err := snapshot.ReadPrompt(t.Context(), root, blue); err != nil || got != "blue#" {
		t.Fatalf("prompt: %s, %v", got, err)
	}
	if got, err := snapshot.ReadPrompt(t.Context(), root, red); err != nil || got != "" {
		t.Fatalf("cross-view prompt: %s, %v", got, err)
	}
	unbound, err := snapshot.OpenExisting(st.Root())
	if err != nil {
		t.Fatal(err)
	}
	if err := unbound.SetStatus(t.Context(), host, cache.Status{Receipt: &cache.Receipt{Device: red}}); err != nil {
		t.Fatal(err)
	}
	if inv, err := snapshot.Discover(t.Context(), root); inv != nil || !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatal("wrong key accepted")
	}
}
