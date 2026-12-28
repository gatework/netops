package replay

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store/environment"
)

func fixture(t *testing.T) (string, environment.Member) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GATEWORK_HOME", "")
	t.Setenv("GATEWORK_DATA_HOME", home)
	t.Setenv("GATEWORK_CONFIG_HOME", t.TempDir())
	t.Setenv("GATEWORK_ENVIRONMENT", "other")
	d := device.Device{ID: "one", Mgmt: netip.MustParseAddr("192.0.2.11"), Platform: "example"}
	at := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	out := capture.Output{Command: "read", Raw: "private", RecordedAt: at}
	proof := cache.CommandReceipt{Command: out.Command, Digest: out.Digest(), ObservedAt: at, Source: cache.SourceCollected}
	r := cache.Receipt{Device: d, Source: proof.Source, Dimensions: []cache.DimensionReceipt{{Dimension: "sample", Status: evidence.StatusComplete, ObservedAt: at, Source: proof.Source, Commands: []cache.CommandReceipt{proof}}}}
	m, err := environment.AttestedMember(r, capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{out}})
	if err != nil {
		t.Fatal(err)
	}
	return bootstrap.VersionedDir(home), m
}

func TestBoundDirectory(t *testing.T) {
	root, m := fixture(t)
	t.Setenv("HOME", "")
	ctx := t.Context()
	reg, err := operator.NewRegistry(Operations(nil, "unit", "lab", true))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	publish := func(id, mod string) {
		t.Helper()
		if err := environment.Publish(ctx, root, "lab", environment.Collection{ID: id, Module: mod, Started: at, Devices: []environment.Member{m}}); err != nil {
			t.Fatal(err)
		}
	}
	publish("a", "unit")
	publish("b", "unit")
	publish("foreign", "other")
	call := func(op string, args object, status string) object {
		t.Helper()
		doc, err := reg.Call(ctx, "unit."+op, args, nil)
		if err != nil || doc["status"] != status {
			t.Fatalf("got %v err %v", doc, err)
		}
		return doc
	}
	current := call("current", object{"dimension": []string{"sample"}, "device_key": m.Receipt.DeviceKey()}, "ok")
	if rows := current["result"].(currentResult).Rows; len(rows) != 1 || rows[0].AttemptID != "b" || rows[0].ObservedSource != cache.SourceCollected {
		t.Fatal(rows)
	}
	call("current", object{"dimension": []string{"missing"}}, "partial")
	call("current", object{"dimension": []string{"sample", "missing"}}, "partial")
	failed := m
	failed.Receipt.Dimensions = []cache.DimensionReceipt{{Dimension: "unavailable", Status: evidence.StatusFailed, Source: cache.SourceUnavailable}}
	failed.Receipt.Source = cache.SourceUnavailable
	failed.Capture.Outputs = nil
	if err := environment.Publish(ctx, root, "lab", environment.Collection{ID: "failed-page", Module: "paging", Started: at, Devices: []environment.Member{failed}}); err != nil {
		t.Fatal(err)
	}
	publish("observed-page", "paging")
	pages, err := operator.NewRegistry(Operations(nil, "paging", "lab", true))
	if err != nil {
		t.Fatal(err)
	}
	page, err := pages.Call(ctx, "paging.current", object{"limit": 1}, nil)
	if err != nil || page["status"] != "partial" || page["result"].(currentResult).NextOffset != 1 {
		t.Fatal(page, err)
	}
	first := call("collections", object{"limit": 1}, "ok")
	if first["result"].(batches).NextBefore != "b" {
		t.Fatal(first)
	}
	publish("c", "unit")
	next := call("collections", object{"limit": 1, "before": "b"}, "ok")
	if rows := next["result"].(batches).Collections; len(rows) != 1 || rows[0].ID != "a" {
		t.Fatal(next)
	}
	call("collections", object{"before": "foreign"}, "partial")
	call("members", object{"collection_id": "foreign"}, "partial")
	got := call("members", object{"collection_id": "a"}, "ok")
	if rows := got["result"].(members).Members; len(rows) != 1 || rows[0].Key != m.Receipt.DeviceKey() || rows[0].Observations != 1 {
		t.Fatal(got)
	}
	for _, input := range []object{{"environment": "other"}, {"limit": 0}, {"limit": 101}, {"offset": 1}, {"before": ".."}} {
		if _, err := reg.Call(ctx, "unit.collections", input, nil); !errors.Is(err, operator.ErrArguments) {
			t.Fatal(input, err)
		}
	}
	op, _ := reg.Lookup("unit.collections")
	scoped := op.WithDeviceAuthorization(ctx, func(string, device.Device) bool { return true })
	if _, err := op.Invoke(scoped, nil); !errors.Is(err, operator.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := op.Invoke(ctx, object{"limit": -1}); !errors.Is(err, operator.ErrArguments) {
		t.Fatal(err)
	}
}

func TestExplicitRefresh(t *testing.T) {
	_, _ = fixture(t)
	var calls int
	var publications []string
	var status string
	var cancel context.CancelFunc
	collect := operator.Operation{ID: "unit.collect", Effect: "collect", InputSchema: object{"type": "object", "additionalProperties": false, "properties": object{"select": object{}, "exclude": object{}, "max-age": object{}, "native-only": object{}, "dimension": object{"type": "array", "minItems": 1, "items": object{"type": "string"}}}}, OutputSchema: operator.ResultSchema(), Invoke: func(ctx context.Context, input object) (object, error) {
		calls++
		if !IsRefresh(ctx, "unit") || IsRefresh(ctx, "other") {
			t.Fatal("refresh context lost")
		}
		if !slices.Equal(input["dimension"].([]string), []string{"cpu"}) || input["native-only"] != true || input["max-age"] != "0s" || !slices.Equal(input["select"].([]string), []string{"site=lab"}) || !slices.Equal(input["exclude"].([]string), []string{"id=one"}) {
			t.Fatalf("collector arguments %v", input)
		}
		evidence.Published(ctx, "elsewhere", "collection_id", "unrelated")
		evidence.Published(ctx, "unit", "ledger_batch", "batch-1")
		for _, id := range publications {
			evidence.Published(ctx, "unit", "collection_id", id)
		}
		if cancel != nil {
			cancel()
			return nil, ctx.Err()
		}
		return object{"schema": "unit.collect.v1", "status": status, "result": nil, "issues": []any{}, "next_actions": []any{}, "evidence": []any{}}, nil
	}}
	reg, err := operator.NewRegistry(Operations([]operator.Operation{collect}, "unit", "lab", true))
	if err != nil {
		t.Fatal(err)
	}
	op, _ := reg.Lookup("unit.refresh")
	input := object{"select": []string{"site=lab"}, "exclude": []string{"id=one"}, "dimension": []string{"cpu"}}
	if _, err := reg.Call(t.Context(), op.ID, input, nil); !errors.Is(err, operator.ErrDenied) {
		t.Fatal(err)
	}
	for _, args := range []object{nil, {"select": []string{}}, {"select": []string{" "}}, {"select": []string{"role=edge"}, "environment": "other"}, {"select": []string{"site=lab"}, "max_age_seconds": 1}} {
		if _, err := op.Invoke(t.Context(), args); !errors.Is(err, operator.ErrArguments) {
			t.Fatalf("invalid direct input %v: %v", args, err)
		}
	}
	if calls != 0 {
		t.Fatal("rejected request was dispatched")
	}
	for _, tc := range []struct {
		published        []string
		status, want, id string
	}{
		{nil, "ok", "partial", ""},
		{[]string{"first", "other"}, "ok", "partial", ""},
		{[]string{"first", "first"}, "ok", "ok", "first"},
		{[]string{"second"}, "failed", "partial", "second"},
	} {
		publications, status = tc.published, tc.status
		doc, err := reg.Call(t.Context(), op.ID, input, operator.Grants{"collect": true})
		if err != nil || doc["status"] != tc.want || doc["result"].(publication).CollectionID != tc.id || (tc.id != "") != (doc["result"].(publication).LedgerBatch == "batch-1") {
			t.Fatalf("output %v %v", doc, err)
		}
	}
	var received string
	ctx := evidence.ObservePublications(t.Context(), func(module, field, id string) {
		if module == "unit" && field == "collection_id" {
			received = id
		}
	})
	ctx, cancel = context.WithCancel(ctx)
	defer cancel()
	publications = []string{"third"}
	if _, err := reg.Call(ctx, op.ID, input, operator.Grants{"collect": true}); !errors.Is(err, context.Canceled) || received != "third" {
		t.Fatal(received, err)
	}
}

func TestModelRejectsUnboundEvidence(t *testing.T) {
	root, m := fixture(t)
	if err := environment.Publish(t.Context(), root, "lab", environment.Collection{ID: "sample", Module: "unit", Devices: []environment.Member{m}}); err != nil {
		t.Fatal(err)
	}
	op := Model("unit", "test", "lab", true, []string{"facts"}, func(context.Context, Request) (Page[string], error) {
		return Page[string]{Rows: []string{"private"}, Total: 1, Evidence: []string{"not-a-proof"}}, nil
	})
	args := object{"collection_id": "sample", "device_key": m.Receipt.DeviceKey()}
	if doc, err := op.Invoke(t.Context(), args); !errors.Is(err, operator.ErrResult) || doc != nil {
		t.Fatal(doc, err)
	}
	args["table"] = "raw"
	if _, err := op.Invoke(t.Context(), args); !errors.Is(err, operator.ErrArguments) {
		t.Fatal(err)
	}
}

func TestLegacyCaptureWithoutProof(t *testing.T) {
	root, m := fixture(t)
	if err := environment.Publish(t.Context(), root, "lab", environment.Collection{ID: "legacy", Module: "unit", Devices: []environment.Member{m}}); err != nil {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(t.Context(), path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "UPDATE private_members SET receipt_json=json_remove(receipt_json,'$.dimensions[0].commands')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	op := Model("unit", "legacy", "lab", true, []string{"facts"}, func(context.Context, Request) (Page[string], error) {
		t.Fatal("decoded a body without a command witness")
		return Page[string]{}, nil
	})
	doc, err := op.Invoke(t.Context(), object{"collection_id": "legacy", "device_key": m.Receipt.DeviceKey()})
	if err != nil || doc["status"] != "partial" || doc["issues"].([]object)[0]["code"] != "receipt_unverified" || len(doc["evidence"].([]string)) != 0 {
		t.Fatalf("legacy replay %v %v", doc, err)
	}
}

func TestCurrentDimensionsAreCompletePerDevice(t *testing.T) {
	root, one := fixture(t)
	ctx := t.Context()
	second := one.Receipt
	second.Device.ID = "two"
	second.Device.Mgmt = netip.MustParseAddr("192.0.2.12")
	second.Dimensions = slices.Clone(second.Dimensions)
	second.Dimensions[0].Dimension = "other"
	two, err := environment.AttestedMember(second, capture.Capture{Host: second.Device.Mgmt, Outputs: one.Capture.Outputs})
	if err != nil {
		t.Fatal(err)
	}
	c := environment.Collection{ID: "disjoint", Module: "unit", Started: time.Now(), Devices: []environment.Member{one, two}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	reg, err := operator.NewRegistry(Operations(nil, "unit", "lab", true))
	if err != nil {
		t.Fatal(err)
	}
	args := object{"dimension": []string{"sample", "other"}, "limit": 1}
	if _, err := reg.Call(ctx, "unit.current", object{"offset": 1}, nil); !errors.Is(err, operator.ErrArguments) {
		t.Fatalf("unbound offset: %v", err)
	}
	for _, offset := range []int{0, 1} {
		doc, err := reg.Call(ctx, "unit.current", args, nil)
		if err != nil || doc["status"] != "partial" || doc["result"].(currentResult).Total != 2 {
			t.Fatalf("offset %d: status=%v err=%v", offset, doc["status"], err)
		}
		if offset == 0 {
			links := doc["next_actions"].([]object)
			if len(links) != 1 {
				t.Fatal(links)
			}
			args = links[0]["arguments"].(object)
			rev := doc["result"].(currentResult).Revision
			if !evidence.Digest(rev).Valid() || args["revision"] != rev || args["offset"] != 1 {
				t.Fatal(args)
			}
		}
	}
}

func TestCurrentMissingMemberAndChangeBoundaries(t *testing.T) {
	root, m := fixture(t)
	t.Setenv("HOME", "")
	ctx := t.Context()
	d := device.Device{ID: "two", Mgmt: netip.MustParseAddr("192.0.2.12"), Platform: "example"}
	failed := environment.Member{Device: d, Receipt: cache.Receipt{Device: d, Source: cache.SourceUnavailable, Failure: failure.CodeIncomplete}}
	c := environment.Collection{ID: "sample", Module: "unit", Started: time.Now(), Devices: []environment.Member{m, failed}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	reg, err := operator.NewRegistry(Operations(nil, "unit", "lab", true))
	if err != nil {
		t.Fatal(err)
	}
	ask := func(args object, status, code string) currentResult {
		t.Helper()
		doc, err := reg.Call(ctx, "unit.current", args, nil)
		if err != nil || doc["status"] != status || code != "" && !slices.ContainsFunc(doc["issues"].([]object), func(issue object) bool { return issue["code"] == code }) {
			t.Fatalf("status %s reason %s: %v, err %v", status, code, doc, err)
		}
		return doc["result"].(currentResult)
	}
	args := object{"dimension": []string{"sample"}}
	if got := ask(args, "partial", "observation_unavailable"); got.Total != 1 {
		t.Fatal(got)
	}
	args["device_key"] = m.Receipt.DeviceKey()
	if got := ask(args, "ok", ""); len(got.Rows) != 1 || got.Rows[0].CollectionID != c.ID {
		t.Fatal(got)
	}
	layout := bootstrap.Env{App: "unit", Environ: bootstrap.Environ(os.Environ())}
	for _, tc := range []struct {
		at     time.Time
		reason string
	}{{time.Time{}, "change_pending"}, {m.Capture.Outputs[0].RecordedAt, "change_invalidated"}} {
		versioned := RevisionedCurrent("unit", "lab", true)
		page, err := versioned.Invoke(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		previous := page["result"].(currentResult).Revision
		if err := environment.RecordChangeBoundary(ctx, layout.ChangeRoot("lab"), "attempt", []device.Device{m.Device}, tc.at, nil); err != nil {
			t.Fatal(err)
		}
		continuation := object{"device_key": args["device_key"], "dimension": args["dimension"], "offset": 1, "revision": previous}
		if _, err := versioned.Invoke(ctx, continuation); !errors.Is(err, operator.ErrArguments) {
			t.Fatalf("expected stale cursor after %s, got %v", tc.reason, err)
		}
		got := ask(args, "partial", tc.reason)
		if len(got.Rows) != 1 || got.Rows[0].CollectionID != "" || !got.Rows[0].ObservedAt.IsZero() || got.Rows[0].AttemptID != c.ID {
			t.Fatal(got)
		}
		history, err := reg.Call(ctx, "unit.members", object{"collection_id": c.ID}, nil)
		if err != nil || len(history["result"].(members).Members) != 2 {
			t.Fatal(history, err)
		}
	}
}

func TestScopedBatchDirectory(t *testing.T) {
	root, m := fixture(t)
	other := m
	other.Receipt.Device.ID = "excluded"
	other.Receipt.Device.Mgmt = netip.MustParseAddr("192.0.2.12")
	other.Device = other.Receipt.Device.Clone()
	other.Capture = capture.Capture{Host: other.Device.Mgmt, DeviceKey: other.Receipt.DeviceKey()}
	other.Receipt.Source = cache.SourceUnavailable
	other.Receipt.Dimensions = nil
	other.Capture.Outputs = nil
	at := time.Now()
	for i, members := range [][]environment.Member{{m}, {other}, {m, other}} {
		if err := environment.Publish(t.Context(), root, "lab", environment.Collection{Module: "unit", ID: []string{"a", "b", "c"}[i], Started: at, Devices: members}); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := operator.NewRegistry(Operations(nil, "unit", "lab", true))
	if err != nil {
		t.Fatal(err)
	}
	op, _ := reg.Lookup("unit.collections")
	ctx := operator.WithCaller(t.Context(), operator.Caller{Environment: "lab", Managed: true})
	ctx = op.WithDeviceAuthorization(ctx, func(module string, d device.Device) bool { return module == "unit" && d.ID == "one" })
	for before, want := range map[string]string{"": "c", "c": "a", "b": ""} {
		args := object{"limit": 1}
		if before != "" {
			args["before"] = before
		}
		doc, err := reg.Call(ctx, op.ID, args, nil)
		if err != nil {
			t.Fatal(err)
		}
		p := doc["result"].(batches)
		if want == "" {
			if doc["status"] != "partial" || len(p.Collections) > 0 {
				t.Fatalf("hidden cursor accepted %+v", doc)
			}
			continue
		}
		if len(p.Collections) != 1 || p.Collections[0].Members != 1 || p.Collections[0].ID != want || p.Collections[0].Failed != 0 || (p.NextBefore != "") != (want == "c") {
			t.Fatalf("scope incorrect %+v", p)
		}
	}
	if _, err := reg.Call(ctx, "unit.current", nil, nil); !errors.Is(err, operator.ErrDenied) {
		t.Fatal("unfiltered view opened")
	}
}

func TestRevisionedCurrentRejectsChangedAttemptsAndFilters(t *testing.T) {
	root, m := fixture(t)
	ctx := t.Context()
	publish := func(id string) {
		if err := environment.Publish(ctx, root, "lab", environment.Collection{ID: id, Module: "unit", Started: time.Now(), Devices: []environment.Member{m}}); err != nil {
			t.Fatal(err)
		}
	}
	publish("one")
	op := RevisionedCurrent("unit", "lab", true)
	doc, err := op.Invoke(ctx, object{})
	if err != nil {
		t.Fatal(err)
	}
	r := doc["result"].(currentResult)
	if !evidence.Digest(r.Revision).Valid() || len(r.Rows) != 1 {
		t.Fatal("missing rows or revision")
	}
	if _, err := op.Invoke(ctx, object{"revision": r.Revision, "offset": 1}); err != nil {
		t.Fatal(err)
	}
	for _, args := range []object{{"offset": 1}, {"revision": r.Revision, "dimension": []string{"sample"}}} {
		if _, err := op.Invoke(ctx, args); !errors.Is(err, operator.ErrArguments) {
			t.Fatal(err)
		}
	}
	publish("two")
	if _, err := op.Invoke(ctx, object{"revision": r.Revision, "offset": 1}); !errors.Is(err, operator.ErrArguments) || operator.ErrorIssue(err).Code != "revision_changed" {
		t.Fatal("stale continuation", err)
	}
}

func TestCurrentReportsConflictAcrossPages(t *testing.T) {
	root, first := fixture(t)
	secondReceipt := first.Receipt.Clone()
	secondReceipt.Device.ID = "two"
	secondReceipt.Device.Mgmt = netip.MustParseAddr("192.0.2.12")
	secondReceipt.Dimensions[0].Commands[0].Identity = cache.IdentityMismatch
	outputs := slices.Clone(first.Capture.Outputs)
	outputs[0].Identity = cache.IdentityMismatch
	second, err := environment.AttestedMember(secondReceipt, capture.Capture{
		Host: secondReceipt.Device.Mgmt, Outputs: outputs,
	})
	if err != nil {
		t.Fatal(err)
	}
	c := environment.Collection{ID: "scope", Module: "unit", Started: time.Now(), Devices: []environment.Member{first, second}}
	if err := environment.Publish(t.Context(), root, "lab", c); err != nil {
		t.Fatal(err)
	}
	reg, err := operator.NewRegistry(Operations(nil, "unit", "lab", true))
	if err != nil {
		t.Fatal(err)
	}
	args := object{"limit": 1}
	for _, offset := range []int{0, 1} {
		doc, err := reg.Call(t.Context(), "unit.current", args, nil)
		if err != nil || doc["status"] != "partial" {
			t.Fatalf("offset %d status=%v err=%v", offset, doc["status"], err)
		}
		args = object{"limit": 1, "offset": 1, "revision": doc["result"].(currentResult).Revision}
		row := doc["result"].(currentResult).Rows[0]
		if valid := row.DeviceKey == first.Receipt.DeviceKey(); valid != row.Status.Complete() || valid != (row.CollectionID != "") {
			t.Errorf("offset %d: %+v", offset, row)
		}
	}
}
