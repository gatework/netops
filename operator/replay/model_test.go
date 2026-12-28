package replay

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store/environment"
)

// A separate, contradictory command must invalidate the entire member
// even when the provider's own table would decode successfully.
func TestPinnedProjectionRejectsSiblingConflict(t *testing.T) {
	root, m := fixture(t)
	ctx := t.Context()
	other := m.Capture.Outputs[0]
	other.Command, other.Identity = "other", cache.IdentityMismatch
	m.Capture.Outputs = append(m.Capture.Outputs, other)
	m.Receipt.Dimensions = append(m.Receipt.Dimensions, cache.DimensionReceipt{
		Dimension: "other", Status: evidence.StatusComplete, Source: cache.SourceCollected, ObservedAt: other.RecordedAt,
		Commands: []cache.CommandReceipt{{Command: other.Command, Digest: other.Digest(), Source: cache.SourceCollected,
			ObservedAt: other.RecordedAt, Identity: other.Identity}},
	})
	c := environment.Collection{ID: "bad", Module: "unit", Started: time.Now(), Devices: []environment.Member{m}}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	key := m.Receipt.DeviceKey()
	args := object{"collection_id": c.ID, "device_key": key}
	called := false
	decode := func(_ context.Context, req Request) (Page[string], error) {
		called = true
		_, ids, gaps := req.Select([]string{"read"})
		return Page[string]{Rows: []string{"observed"}, Total: 1, Evidence: ids, Gaps: gaps}, nil
	}
	for _, op := range []operator.Operation{
		Model("unit", "test", "lab", true, []string{"facts"}, decode),
		Reproject("unit", "test", "lab", true, "1", []string{"facts"}, decode),
	} {
		called = false
		doc, err := op.Invoke(ctx, args)
		if err != nil || called || doc["status"] != "partial" || len(doc["evidence"].([]string)) != 0 ||
			!slices.ContainsFunc(doc["issues"].([]object), func(i object) bool { return i["code"] == "identity_mismatch" }) {
			t.Errorf("%s decoded=%t status=%v evidence=%v err=%v", op.ID, called, doc["status"], doc["evidence"], err)
		}
	}
	reg, err := operator.NewRegistry(Operations(nil, "unit", "lab", true))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := reg.Call(ctx, "unit.members", object{"collection_id": c.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rows := doc["result"].(members).Members; len(rows) != 1 || rows[0].Failure != failure.CodeDrifted || len(doc["next_actions"].([]object)) != 0 {
		t.Errorf("members=%v links=%v", rows, doc["next_actions"])
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	ref := environment.CollectionRef{ID: c.ID, Environment: "lab", Module: c.Module}
	historical, err := environment.PinnedMember(ctx, path, ref, key)
	if err != nil || !historical.Receipt.IdentityConflict() || len(historical.Capture.Outputs) != 2 {
		t.Fatal("private history must remain reproducible", err)
	}
	req := Request{Member: historical.Member, Ref: ref, DeviceKey: key, proofs: historical.Proofs}
	if _, ok := req.Reference(1); ok {
		t.Error("conflicting member provided an observation reference")
	}
	if out, ids, gaps := req.Select([]string{"read"}); len(out.Outputs) != 0 || len(ids) != 0 || !slices.Equal(gaps, []string{"identity_mismatch"}) {
		t.Errorf("selected conflicting observations: %d outputs, ids=%v, gaps=%v", len(out.Outputs), ids, gaps)
	}
}
