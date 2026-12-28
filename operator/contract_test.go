package operator_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/operator"
)

func TestCatalogContract(t *testing.T) {
	t.Parallel()
	a := operator.Operation{ID: "wireless.current", Effect: "read", Route: []string{"netops", "evidence", "wireless.current"}, InputSchema: map[string]any{"type": "object"}}
	b := operator.Operation{ID: "fabric.current", Effect: "read"}
	status, err := operator.InspectCatalog("test", []operator.Operation{a, b})
	if err != nil || len(status.Operations) != 2 || status.Operations[0].ID != b.ID {
		t.Fatal(status, err)
	}
	if _, err := operator.InspectCatalog("bad", []operator.Operation{a, a}); err == nil {
		t.Fatal("duplicate ID accepted")
	}
	raw, err := json.Marshal(status)
	if err != nil || strings.Contains(string(raw), "/Users/") || strings.Contains(string(raw), "/home/") {
		t.Fatal("unredacted build info", err)
	}
	original := status.Operations[1]
	verify := func(op operator.Operation, changed bool) {
		t.Helper()
		got, err := operator.DescribeContract(op)
		if err != nil || (got.Fingerprint != original.Fingerprint) != changed {
			t.Fatal(got, err)
		}
	}
	a.Description = "translated"
	verify(a, false)
	restricted := operator.DeclareAccess([]operator.Operation{a}, []operator.AccessGroup{{Effect: "read", Permission: "sensitive_read", Scope: "device_filter", Names: "current"}})
	verify(restricted[0], true)
	a.InputSchema["required"] = []string{"revision"}
	verify(a, true)
	delete(a.InputSchema, "required")
	a.OutputSchema = map[string]any{"type": "object"}
	verify(a, true)
	a.OutputSchema = nil
	a.Route[1] = "changed"
	verify(a, true)
}
