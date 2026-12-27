package snapshot_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestPinnedCommandsVerifyOnlyRequestedBodies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dev := device.Device{ID: "edge", Mgmt: netip.MustParseAddr("192.0.2.8"), Platform: "switch"}
	inv, _ := device.New([]device.Device{dev})
	at := time.Unix(1000, 0).UTC()
	observed := capture.Capture{Host: dev.Mgmt, Outputs: []capture.Output{
		{Command: "show ports", Raw: "port one", RecordedAt: at},
		{Command: "show clock", Raw: "midnight", RecordedAt: at},
	}}
	source, env := t.TempDir(), t.TempDir()
	if err := snapshot.WriteExport(ctx, filepath.Join(source, dev.Mgmt.String()), "lab", dev, observed); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(env, "cache")
	_, issued, err := snapshot.ImportSet(ctx, cache, "lab", inv, source, false)
	if err != nil {
		t.Fatal(err)
	}
	set, err := snapshot.OpenBoundSet(ctx, cache, "lab", issued.ID, inv)
	if err != nil {
		t.Fatal(err)
	}
	if set.RuntimeDir() != filepath.Join(env, "snapshots", issued.ID, "runtime") {
		t.Fatalf("unexpected immutable root %q", set.RuntimeDir())
	}
	ids, err := snapshot.SetIDs(cache)
	if err != nil || len(ids) != 1 || ids[0] != issued.ID {
		t.Fatalf("set IDs %v, %v", ids, err)
	}
	if err := set.VerifyMember(ctx, dev.Mgmt); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(set.RuntimeDir(), dev.Mgmt.String())
	outputs, err := filepath.Glob(filepath.Join(dir, "*.txt"))
	if err != nil || len(outputs) != 2 {
		t.Fatalf("unexpected device files: %v, %v", outputs, err)
	}
	if err := os.Remove(outputs[1]); err != nil {
		t.Fatal(err)
	}
	portsOnly := func(command string) bool { return command == "show ports" }
	c, err := set.ReadCommands(ctx, dev.Mgmt, portsOnly)
	if err != nil || len(c.Outputs) != 1 || c.Outputs[0].Raw != "port one" {
		t.Fatalf("selected read: %v %v", c, err)
	}
	if err := set.VerifyMember(ctx, dev.Mgmt); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("full verification missed an absent body: %v", err)
	}
	// A replacement body with a matching replacement sidecar still differs
	// from the original immutable member digest.
	sidecar := strings.TrimSuffix(outputs[0], ".txt") + ".json"
	meta, err := snapshot.ReadSidecar(ctx, sidecar)
	if err != nil {
		t.Fatal(err)
	}
	fake := "port two"
	meta.SHA256 = string(evidence.DigestString(fake))
	body, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidecar, body, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outputs[0], []byte(fake), 0600); err != nil {
		t.Fatal(err)
	}
	if c, err := set.ReadCommands(ctx, dev.Mgmt, portsOnly); !errors.Is(err, snapshot.ErrCorrupt) || len(c.Outputs) != 0 {
		t.Fatalf("accepted substituted receipts: %v, %v", c, err)
	}
}

func TestPinnedConfigurationIsIndependentOfLiveCache(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dev := device.Device{ID: "router", Name: "router", Mgmt: netip.MustParseAddr("192.0.2.8"), Platform: "switch"}
	inv, _ := device.New([]device.Device{dev})
	root, source := t.TempDir(), t.TempDir()
	cache := filepath.Join(root, "cache")
	const file = "router-192.0.2.8.txt"
	const original = "hostname original"
	if err := os.WriteFile(filepath.Join(source, file), []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	_, set, err := snapshot.ImportSet(ctx, cache, "lab", inv, source, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(cache); err != nil {
		t.Fatal(err)
	}
	fixed, err := snapshot.OpenSet(ctx, cache, set.ID)
	if err != nil {
		t.Fatal(err)
	}
	body, m, err := fixed.ReadConfig(ctx, dev.Mgmt)
	if err != nil || body != original || m.Digest != evidence.DigestString(original) || m.ObservedAt.IsZero() || m.TimeBasis == "" {
		t.Fatalf("configuration read: %q, %v, %v", body, m, err)
	}
	if err := os.WriteFile(filepath.Join(fixed.ConfigDir(), file), []byte("hostname modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if body, _, err := fixed.ReadConfig(ctx, dev.Mgmt); body != "" || !errors.Is(err, snapshot.ErrCorrupt) {
		t.Fatalf("accepted tampered configuration: %q, %v", body, err)
	}
	if err := os.Remove(filepath.Join(fixed.ConfigDir(), file)); err != nil {
		t.Fatal(err)
	}
	if err := fixed.VerifyMember(ctx, dev.Mgmt); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing stored body: %v", err)
	}
	if _, err := os.Stat(cache); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("fixed reads recreated live state: %v", err)
	}
	if _, repeated, err := snapshot.ImportSet(ctx, cache, "lab", inv, source, false); repeated != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("repeat import accepted damaged published set: %v, %v", repeated, err)
	}
}
