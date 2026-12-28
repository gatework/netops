// Package replaytest provides offline contract checks for evidence providers.
// It belongs in consumer test files only and never performs device I/O.
package replaytest

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/operator/replay"
	"github.com/gatework/netops/v2/store/environment"
)

// Publish isolates runtime paths and publishes a single synthetic observation.
// It changes the process environment and must run in a nonparallel test.
func Publish(t *testing.T, req replay.Request) string {
	t.Helper()
	data := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GATEWORK_CONFIG_HOME", t.TempDir())
	t.Setenv("GATEWORK_DATA_HOME", data)
	t.Setenv("GATEWORK_ENVIRONMENT", "different")
	c := environment.Collection{ID: req.Ref.ID, Module: req.Ref.Module, Devices: []environment.Member{req.Member}}
	for _, out := range req.Member.Capture.Outputs {
		if c.Started.IsZero() || out.RecordedAt.Before(c.Started) {
			c.Started = out.RecordedAt
		}
		if out.RecordedAt.After(c.Finished) {
			c.Finished = out.RecordedAt
		}
	}
	root := bootstrap.VersionedDir(data)
	if err := environment.Publish(t.Context(), root, req.Ref.Environment, c); err != nil {
		t.Fatal(err)
	}
	return root
}

// Catalog checks that binding an environment preserves every reviewed operation
// and removes the request's ability to select a different environment.
func Catalog(t *testing.T, open, bound []operator.Operation, count int) {
	t.Helper()
	if len(bound) != count || len(bound) != len(open) {
		t.Fatalf("review operation counts and access declarations: bound=%d unbound=%d", len(bound), len(open))
	}
	for i, item := range bound {
		props, _ := item.InputSchema["properties"].(map[string]any)
		permission, resource := item.ManagedAccess()
		if _, ok := props["environment"]; ok || item.ID != open[i].ID || permission == "" || resource == "" {
			t.Errorf("catalog or access mismatch for %s", item.ID)
		}
	}
}

// Access checks native declarations and the grant boundary without running a collector.
func Access(t *testing.T, r *operator.Registry, module, modelPermission string) {
	t.Helper()
	for _, rule := range []struct{ name, effect, permission string }{
		{"current", "read", "read"}, {"collections", "read", "read"}, {"members", "read", "read"},
		{"model", "read", modelPermission}, {"refresh", "collect", "collect"},
	} {
		item, ok := r.Lookup(module + "." + rule.name)
		permission, resource := item.ManagedAccess()
		want := "environment"
		if rule.name == "refresh" {
			want = "observation"
		}
		if !ok || permission != rule.permission || item.Effect != rule.effect || resource != want || len(item.Route) != 0 {
			t.Fatalf("unexpected access for %s: %v %s/%s/%s %q", rule.name, ok, item.Effect, permission, resource, item.Route)
		}
	}
	item, _ := r.Lookup(module + ".current")
	props, _ := item.InputSchema["properties"].(map[string]any)
	if props["revision"] == nil {
		t.Fatalf("%s.current does not declare revision", module)
	}
	if _, err := r.Call(t.Context(), module+".current", map[string]any{"offset": 1}, nil); !errors.Is(err, operator.ErrArguments) {
		t.Fatalf("%s.current accepted offset without revision: %v", module, err)
	}
	if _, err := r.Call(t.Context(), module+".refresh", nil, nil); !errors.Is(err, operator.ErrDenied) {
		t.Fatalf("read can refresh: %v", err)
	}
}

// Discover traverses the real collection and member listings. It returns the
// model arguments as reported by the provider, checking each against req.
func Discover(t *testing.T, r *operator.Registry, req replay.Request, private string) map[string]any {
	t.Helper()
	read := func(action string, args map[string]any, field string) string {
		t.Helper()
		doc, err := r.Call(t.Context(), req.Ref.Module+"."+action, args, nil)
		if err != nil || doc["status"] != "ok" {
			t.Fatalf("%s discovery: %v", action, err)
		}
		body, err := json.Marshal(doc)
		if err != nil || private != "" && bytes.Contains(body, []byte(private)) {
			t.Fatalf("invalid or private %s response", action)
		}
		var envelope struct{ Result map[string]json.RawMessage }
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatal(err)
		}
		var rows []map[string]any
		if err := json.Unmarshal(envelope.Result[action], &rows); err != nil || len(rows) != 1 {
			t.Fatalf("expected a single %s row: %v", action, err)
		}
		value, _ := rows[0][field].(string)
		return value
	}
	id := read("collections", map[string]any{"limit": 1}, "collection_id")
	key := read("members", map[string]any{"collection_id": id, "limit": 1}, "device_key")
	if id != req.Ref.ID || key != req.DeviceKey {
		t.Fatal("discovered a foreign observation")
	}
	return map[string]any{"collection_id": id, "device_key": key}
}

// Isolation checks the bound model's authorization, input validation and
// missing-evidence behavior. It also calls the provider without the registry.
func Isolation(t *testing.T, r *operator.Registry, req replay.Request) {
	t.Helper()
	target := req.Ref.Module + ".model"
	input := map[string]any{"collection_id": req.Ref.ID, "device_key": req.DeviceKey}
	item, ok := r.Lookup(target)
	if !ok {
		t.Fatalf("missing %s", target)
	}
	ctx := item.WithDeviceAuthorization(t.Context(), func(string, device.Device) bool { return true })
	if _, err := r.Call(ctx, target, input, nil); !errors.Is(err, operator.ErrDenied) {
		t.Fatalf("device-scoped authorization: %v", err)
	}
	for name, value := range map[string]any{"environment": "foreign", "command": "private", "table": "credentials", "limit": 101, "offset": -1, "file": "private", "device_key": ""} {
		args := maps.Clone(input)
		args[name] = value
		if _, err := r.Call(t.Context(), target, args, nil); !errors.Is(err, operator.ErrArguments) {
			t.Errorf("bound model accepted %q: %v", name, err)
		}
		if _, err := item.Invoke(t.Context(), args); !errors.Is(err, operator.ErrArguments) {
			t.Errorf("provider accepted %q: %v", name, err)
		}
	}
	for key, value := range map[string]string{"collection_id": "absent", "device_key": strings.Repeat("0", 64)} {
		args := maps.Clone(input)
		args[key] = value
		doc, err := r.Call(t.Context(), target, args, nil)
		if err != nil || doc["status"] != "partial" {
			t.Fatalf("expected missing %s gap: %v", key, err)
		}
	}
}

// Reproject checks the read-only contract against a real private collection.
func Reproject(t *testing.T, req replay.Request, ops []operator.Operation, private string) {
	t.Helper()
	root := Publish(t, req)
	path, err := environment.Path(root, req.Ref.Environment)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := operator.NewRegistry(ops)
	if err != nil {
		t.Fatal(err)
	}
	id := req.Ref.Module + ".reproject"
	op, ok := r.Lookup(id)
	permission, scope := op.ManagedAccess()
	if !ok || op.Effect != "read" || permission != "read" || scope != "environment" {
		t.Fatalf("invalid permissions %s", id)
	}
	args := map[string]any{"collection_id": req.Ref.ID, "device_key": req.DeviceKey, "limit": 1}
	doc, err := r.Call(t.Context(), id, args, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(doc)
	if err != nil || !bytes.Contains(body, []byte(`"parser_version":`)) || !bytes.Contains(body, []byte(`"observation_id":`)) || !bytes.Contains(body, []byte(`"rows":[{`)) || bytes.Contains(body, []byte(private)) {
		t.Fatalf("missing facts or leaked private fields: %s (%v)", body, err)
	}
	if bytes.Contains(body, []byte(`"next_offset":`)) && !bytes.Contains(body, []byte(`"operation":"`+id+`"`)) {
		t.Fatalf("wrong continuation: %s", body)
	}
	args["environment"] = "other"
	if _, err := r.Call(t.Context(), id, args, nil); !errors.Is(err, operator.ErrArguments) {
		t.Fatalf("scope override: %v", err)
	}
	delete(args, "environment")
	delete(args, "collection_id")
	if _, err := r.Call(t.Context(), id, args, nil); !errors.Is(err, operator.ErrArguments) {
		t.Fatalf("unbound query: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("changed source collection")
	}
}
