package snapshot_test

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/snapshot"
)

var (
	host = netip.MustParseAddr("192.0.2.1")
	t0   = time.Date(2026, 11, 13, 7, 47, 25, 0, time.UTC)
)

func TestListStatusHostsIncludesStatusOnly(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetStatus(t.Context(), host, cache.Status{LastAttempt: t0, Failure: failure.CodeTimeout}); err != nil {
		t.Fatal(err)
	}
	hosts, err := snapshot.ListStatusHosts(st.Root())
	if err != nil || len(hosts) != 1 || hosts[0] != host {
		t.Fatalf("status-only hosts: %v %v", hosts, err)
	}
	path := filepath.Join(st.Root(), "missing")
	if _, err := snapshot.ListStatusHosts(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing root: %v", err)
	}
}

func TestStore_roundTripAndMerge(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := capture.Capture{Host: host, Prompt: "<AC1>", Outputs: []capture.Output{
		{Command: "display clients", Raw: "display clients\r\n3 clients\r\n<AC1>", RecordedPrompts: &capture.Prompts{Before: "\x00<AC1>", After: "<AC1>"}, RecordedAt: t0, Duration: 12 * time.Millisecond},
		{Command: "display rf", Failure: failure.CodeRejected, RecordedAt: t0},
	}}
	if err := st.Save(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.Load(t.Context(), host)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if o, _ := got.Answer("display clients"); o.Raw != c.Outputs[0].Raw || !o.RecordedAt.Equal(t0) || o.Duration != 12*time.Millisecond || o.RecordedPrompts == nil || *o.RecordedPrompts != *c.Outputs[0].RecordedPrompts {
		t.Errorf("output %+v", o)
	}
	if o, _ := got.Output("display rf"); o.Failure != failure.CodeRejected {
		t.Errorf("failure %+v", o)
	}
	merged, err := st.Merge(t.Context(), capture.Capture{Host: host, Outputs: []capture.Output{{Command: "display rf", Raw: "ok", RecordedAt: t0.Add(time.Hour)}}})
	if err != nil || len(merged.Outputs) != 2 {
		t.Fatalf("merge %v %v", merged, err)
	}
	if err := st.SetStatus(t.Context(), host, cache.Status{LastAttempt: t0, Failure: failure.CodeTimeout}); err != nil {
		t.Fatal(err)
	}
	if s, ok, _ := st.Status(t.Context(), host); !ok || s.Failure != failure.CodeTimeout {
		t.Errorf("status %+v", s)
	}
	hosts, _ := st.Hosts()
	if len(hosts) != 1 || hosts[0] != host {
		t.Errorf("hosts %v (status and lock directories must not count)", hosts)
	}
}

// TestReadDir_netConnectorLayout reads a synthetic directory in the layout
// written by net-connector batches, which has no schema field.
func TestReadDir_netConnectorLayout(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "192.0.2.7")
	_ = os.Mkdir(dir, 0o700)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("01-screen-length-disable.output", "screen-length disable\r\r\n<AC7>")
	write("01-screen-length-disable.json", `{"command":"screen-length disable","success":true,"duration_ms":188,"bytes":`+fmt.Sprint(len("screen-length disable\r\r\n<AC7>"))+`,`+
		`"sha256":"`+sha("screen-length disable\r\r\n<AC7>")+`","prompt_before":"\u0000<AC7>","prompt_after":"<AC7>","recorded_at":"2026-11-13T07:47:25Z"}`)
	write("02-display-x.json", `{"command":"display x","success":false,"bytes":0,"sha256":"","error":"deadline_exceeded","recorded_at":"2026-11-13T07:47:26Z"}`)
	c, err := snapshot.ReadDir(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Prompt != "<AC7>" || len(c.Outputs) != 2 {
		t.Fatalf("capture %+v", c)
	}
	if o, _ := c.Output("display x"); o.Failure != failure.CodeTimeout {
		t.Errorf("legacy code %q", o.Failure)
	}
	write("01-screen-length-disable.output", "tampered")
	if _, err := snapshot.ReadDir(t.Context(), dir); !errors.Is(err, snapshot.ErrCorrupt) {
		t.Errorf("tampering: %v", err)
	}
}

func TestLoadMissingDeviceAndMissingOutput(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.Load(t.Context(), host); ok || err != nil {
		t.Fatalf("missing device: found=%t err=%v", ok, err)
	}
	dir := filepath.Join(st.Root(), host.String())
	if err := st.Save(t.Context(), capture.Capture{Host: host, Outputs: []capture.Output{{Command: "clock", Raw: "1"}}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "01-clock.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LoadAll(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing output: %v", err)
	}
}

func TestInterruptedReplacementPreservesCapture(t *testing.T) {
	t.Parallel()
	st, err := snapshot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := capture.Capture{Host: host, Outputs: []capture.Output{{Command: "show clock", Raw: "before", RecordedAt: t0}}}
	if err := st.Save(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(st.Root(), host.String())
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	got, err := st.LoadAll(t.Context())
	if err != nil || len(got) != 1 || len(got[0].Outputs) != 1 || got[0].Outputs[0].Raw != "before" {
		t.Fatalf("recover capture: %v %v", got, err)
	}
}

func TestEmptySnapshotOutputIntegrity(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), host.String())
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		schema int
		digest string
		want   error
	}{
		{0, "", nil},
		{0, sha(""), nil},
		{0, sha("different"), snapshot.ErrCorrupt},
		{1, sha(""), os.ErrNotExist},
	} {
		body := fmt.Sprintf(`{"command":"clock","schema":%d,"bytes":0,"sha256":%q}`, tc.schema, tc.digest)
		if err := os.WriteFile(filepath.Join(dir, "01-clock.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.ReadDir(t.Context(), dir); !errors.Is(err, tc.want) {
			t.Errorf("schema %d digest %q: got %v want %v", tc.schema, tc.digest, err, tc.want)
		}
	}
}

func TestLegacyUnversionedBodies(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "show")
	if err := os.WriteFile(path+".output", []byte("answer"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		meta        string
		ok, corrupt bool
	}{
		{`{"command":"show"}`, true, false},
		{`{"command":"show","success":false}`, false, false},
		{`{"command":"show","error":"command_failed"}`, false, false},
		{`{"command":"show","bytes":0}`, false, true},
		{fmt.Sprintf(`{"command":"show","schema":1,"success":true,"sha256":%q}`, sha("answer")), false, true},
		{`{"command":"show","schema":1,"success":true,"bytes":6}`, false, true},
		{`{"command":"show","schema":1}`, false, true},
	} {
		if err := os.WriteFile(path+".json", []byte(tc.meta), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := snapshot.ReadLegacyDir(t.Context(), dir, nil)
		if errors.Is(err, snapshot.ErrCorrupt) != tc.corrupt || !tc.corrupt && (err != nil || len(c.Outputs) != 1 || c.Outputs[0].OK() != tc.ok) {
			t.Errorf("%s: %+v, %v", tc.meta, c, err)
		}
	}
}

func TestReadDirUsesLiteralDirectory(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "backups[1]", host.String())
	if _, err := snapshot.ReadDir(t.Context(), dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing device directory: %v", err)
	}
	want := capture.Output{Command: "show clock", Raw: "ok", RecordedAt: t0}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := snapshot.WriteDir(t.Context(), dir, capture.Capture{Host: host, Outputs: []capture.Output{want}}); err != nil {
		t.Fatal(err)
	}
	got, err := snapshot.ReadDir(t.Context(), dir)
	if err != nil || len(got.Outputs) != 1 || got.Outputs[0].Raw != want.Raw {
		t.Fatalf("literal directory: %d outputs, err %v", len(got.Outputs), err)
	}
}

func TestStore_ImportAndPrune(t *testing.T) {
	t.Parallel()
	src, _ := snapshot.Open(t.TempDir())
	dev := device.Device{ID: "test", Mgmt: host, Platform: "nxos"}
	if err := snapshot.WriteExport(t.Context(), filepath.Join(src.Root(), host.String()), "lab", dev, capture.Capture{Host: host, Outputs: []capture.Output{{Command: "a", Raw: "x", RecordedAt: t0}}}); err != nil {
		t.Fatal(err)
	}
	dst, _ := snapshot.Open(t.TempDir())
	inv, _ := device.New([]device.Device{dev})
	results := make(chan snapshot.ImportResult, 2)
	for range cap(results) {
		go func() {
			r, _, err := snapshot.ImportSet(t.Context(), dst.Root(), "lab", inv, src.Root(), false)
			if err != nil {
				t.Errorf("import: %v", err)
			}
			results <- r
		}()
	}
	first, second := <-results, <-results
	if first.Devices != 1 || second.Devices != 1 || first.Updated+second.Updated != 1 {
		t.Fatalf("concurrent imports: %+v, %+v", first, second)
	}
	if r, _, _ := snapshot.ImportSet(t.Context(), dst.Root(), "lab", inv, src.Root(), false); r.Updated != 0 {
		t.Error("re-import of older data updated the store")
	}
	for _, name := range []string{"192.0.2.99.old", ".192.0.2.1.notes"} {
		if err := os.Mkdir(filepath.Join(dst.Root(), name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Mkdir(filepath.Join(dst.Root(), ".192.0.2.1.123"), 0o700)
	if n, _ := dst.Prune(time.Now().Add(time.Hour)); n != 1 {
		t.Errorf("pruned %d", n)
	}
}

func TestFleetCacheMissDoesNotCreateDeviceStores(t *testing.T) {
	root := filepath.Join(t.TempDir(), "absent")
	inv, _ := device.New([]device.Device{{ID: "leaf", Mgmt: host, Platform: "cisco_nxos"}})
	f := snapshot.NewFleet(root, inv)
	if got, err := f.LoadAll(t.Context()); len(got) != 0 || err != nil {
		t.Fatalf("captures %v: %v", got, err)
	}
	if _, ok, err := f.Status(t.Context(), host); ok || err != nil {
		t.Fatalf("status %v: %v", ok, err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cache miss created root: %v", err)
	}
	if err := f.SetStatus(t.Context(), host, cache.Status{LastAttempt: t0}); err != nil {
		t.Fatal(err)
	}
	if st, ok, err := f.Status(t.Context(), host); !ok || err != nil || !st.LastAttempt.Equal(t0) {
		t.Fatalf("persisted status %+v: %v", st, err)
	}
}
