package snapshot_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/snapshot"
)

func TestNumericSequencePreservesRepeatedAnswers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(st.Root(), host.String())
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 100; i++ {
		raw := fmt.Sprint(i)
		meta := snapshot.Sidecar{Schema: snapshot.Schema, Host: host, Sequence: i, Command: "repeat", Success: i < 100,
			Bytes: len(raw), SHA256: string(evidence.DigestString(raw))}
		if !meta.Success {
			meta.Error = string(failure.CodeTimeout)
		}
		body, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Join(dir, fmt.Sprintf("%02d-repeat", i))
		if err := os.WriteFile(base+".txt", []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(base+".json", body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, commands := range [][]string{nil, {"repeat"}} {
		got, ok, err := st.LoadCommands(ctx, host, commands)
		if err != nil || !ok || len(got.Outputs) != 100 {
			t.Fatalf("loaded %d outputs: %v", len(got.Outputs), err)
		}
		for i, o := range got.Outputs {
			if o.Raw != fmt.Sprint(i+1) {
				t.Fatalf("output %d has value %q", i+1, o.Raw)
			}
		}
		if _, ok := got.Answer("repeat"); ok {
			t.Fatal("out-of-order success concealed the last failure")
		}
	}
}

func TestBoundCaptureRejectsMismatchedMetadata(t *testing.T) {
	ctx := t.Context()
	d := device.Device{ID: "sw", Mgmt: host, Platform: "switch"}
	st, err := snapshot.OpenDevice(t.TempDir(), d)
	if err != nil {
		t.Fatal(err)
	}
	c := capture.Capture{Host: host, Outputs: []capture.Output{{Command: "read", Raw: "ok"}, {Command: "empty"}}}
	if err := st.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(st.Root(), host.String(), "02-empty.json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"device_key", "other"}, {"host", "192.0.2.2"}, {"sequence", 1}, {"bytes", nil}, {"sha256", ""}, {"success", nil}, {"error", "timeout"}, {"schema", 1},
	} {
		t.Run(tc.key, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal(body, &m); err != nil {
				t.Fatal(err)
			}
			m[tc.key] = tc.value
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := st.LoadCommands(ctx, host, []string{"read"}); !errors.Is(err, snapshot.ErrCorrupt) {
				t.Fatalf("selected read accepted mismatched %s: %v", tc.key, err)
			}
			if err := st.MergeCommands(ctx, c); !errors.Is(err, snapshot.ErrCorrupt) {
				t.Fatalf("merged into corrupt generation: %v", err)
			}
		})
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	c.DeviceKey = "another"
	if err := st.Save(ctx, c); err == nil {
		t.Fatal("saved a different inventory device")
	}
	c.DeviceKey = ""
	c.Host = netip.MustParseAddr("192.0.2.2")
	if _, err := st.Merge(ctx, c); err == nil {
		t.Fatal("merged a different management address")
	}
	other := d
	other.ID = "other"
	if err := st.SetStatus(ctx, host, cache.Status{Receipt: &cache.Receipt{Device: other}}); err == nil {
		t.Fatal("saved a different inventory receipt")
	}
}

func TestStatusUsesCanonicalAddress(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := st.SetStatus(ctx, netip.MustParseAddr("::ffff:192.0.2.1"), cache.Status{LastAttempt: t0}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := st.Status(ctx, host); err != nil || !ok || !got.LastAttempt.Equal(t0) {
		t.Fatalf("status %+v, %v", got, err)
	}
	if err := st.SetStatus(ctx, netip.MustParseAddr("fe80::1%eth0"), cache.Status{}); err == nil {
		t.Fatal("saved zoned address")
	}
}

func TestMixedUnversionedExportRetainsDirectoryOrder(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), host.String())
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{"7-a", "100-b", "z-other"} {
		if err := os.WriteFile(filepath.Join(dir, base+".json"), []byte(`{"command":"repeat","success":true,"bytes":1}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, base+".output"), []byte(base[:1]), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := snapshot.ReadDir(t.Context(), dir)
	if err != nil || len(c.Outputs) != 3 || c.Outputs[0].Raw != "1" || c.Outputs[1].Raw != "7" || c.Outputs[2].Raw != "z" {
		t.Fatalf("mixed export %+v, %v", c, err)
	}
}

func TestMergeAppendsAfterSequenceGaps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := capture.Capture{Host: host, Outputs: []capture.Output{{Command: "a"}, {Command: "a"}, {Command: "a"}, {Command: "b"}}}
	if err := st.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"a", "c"} {
		if err := st.MergeCommands(ctx, capture.Capture{Host: host, Outputs: []capture.Output{{Command: command, Raw: "new"}}}); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := st.Load(ctx, host)
	if err != nil || !ok || len(got.Outputs) != 3 || got.Outputs[0].Command != "a" || got.Outputs[1].Command != "b" || got.Outputs[2].Command != "c" {
		t.Fatalf("appended command order %+v, %v", got.Outputs, err)
	}
}

func TestPrivateSnapshotRequiresCommandPairs(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"missing receipt", "linked body", "legacy body"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			st, err := snapshot.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			c := capture.Capture{Host: host, Outputs: []capture.Output{
				{Command: "clock", Raw: "one"}, {Command: "version", Raw: "two"},
			}}
			if err := st.Save(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			base := filepath.Join(st.Root(), host.String(), "01-clock")
			switch fault {
			case "missing receipt":
				err = os.Remove(base + ".json")
			case "linked body":
				other := filepath.Join(st.Root(), "other")
				if err = os.Rename(base+".txt", other); err == nil {
					err = os.Symlink(other, base+".txt")
				}
			case "legacy body":
				err = os.Rename(base+".txt", base+".output")
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, ok, err := st.Load(t.Context(), host); ok || !errors.Is(err, snapshot.ErrCorrupt) {
				t.Errorf("loaded an incomplete generation, found=%v err=%v", ok, err)
			}
			// Command selection skips unrelated body bytes, but still checks
			// that every stored output has an unambiguous receipt.
			if _, ok, err := st.LoadCommands(t.Context(), host, []string{"version"}); ok || !errors.Is(err, snapshot.ErrCorrupt) {
				t.Errorf("accepted invalid metadata when filtering, found=%v err=%v", ok, err)
			}
		})
	}
}
