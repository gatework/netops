package replaytest

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/operator/replay"
)

// ModelTable exercises one real table through both registry forms. It requires
// a nonempty, complete reference page starting at zero. As with Publish, the
// calling test must not run in parallel.
func ModelTable[T any](t *testing.T, req replay.Request, open, bound []operator.Operation, page replay.Page[T], private string) {
	t.Helper()
	if req.Table == "" || req.Offset != 0 || len(page.Rows) == 0 || len(page.Evidence) == 0 || len(page.Gaps) != 0 {
		t.Fatal("expected a populated reference table")
	}
	Publish(t, req)
	for i, items := range [][]operator.Operation{open, bound} {
		r, err := operator.NewRegistry(items)
		if err != nil {
			t.Fatal(err)
		}
		args := map[string]any{"collection_id": req.Ref.ID, "device_key": req.DeviceKey, "table": req.Table, "limit": 1}
		if i == 0 {
			args["environment"] = req.Ref.Environment
		}
		for _, offset := range []int{0, page.Total} {
			args["offset"] = offset
			doc, err := r.Call(t.Context(), req.Ref.Module+".model", args, nil)
			if err != nil || doc["status"] != "ok" {
				t.Fatalf("model %s, offset %d: %v (%v)", req.Table, offset, err, doc["status"])
			}
			checkTable(t, doc, req, page, offset, private)
		}
	}
}

func checkTable[T any](t *testing.T, doc map[string]any, req replay.Request, want replay.Page[T], offset int, private string) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil || private != "" && bytes.Contains(raw, []byte(private)) {
		t.Fatal("model encoding failed or contained private data")
	}
	var result struct {
		Result struct {
			Environment, Table string
			DeviceKey          string `json:"device_key"`
			CollectionID       string `json:"collection_id"`
			Observations       []struct {
				ID string `json:"observation_id"`
			}
			Rows                 []T
			Total, Offset, Limit int
		}
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	got := result.Result
	if got.Table != req.Table || got.Environment != req.Ref.Environment || got.DeviceKey != req.DeviceKey || got.CollectionID != req.Ref.ID || got.Total != want.Total || got.Limit != 1 || got.Offset != offset || len(got.Rows) != min(1, want.Total-offset) {
		t.Fatal("registry lost table identity or pagination")
	}
	var ids []string
	for _, o := range got.Observations {
		ids = append(ids, o.ID)
	}
	if !slices.Equal(ids, want.Evidence) {
		t.Fatal("registry lost evidence")
	}
	if offset == 0 {
		a, err := json.Marshal(got.Rows[0])
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(want.Rows[0])
		if err != nil || !bytes.Equal(a, b) {
			t.Fatal("registry changed projected row")
		}
	}
}
