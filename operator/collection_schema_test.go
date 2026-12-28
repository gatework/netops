package operator

import (
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/gatework/netops/v2/bootstrap"
)

// A recorded observation must survive the same nested result validation used
// by REST and MCP, including the human-readable duration fields.
func TestCollectionResultWireShape(t *testing.T) {
	t.Parallel()
	type receipt struct {
		Concurrency *bootstrap.ResolvedCollection `json:"concurrency,omitempty"`
	}
	limits, err := (*bootstrap.Environment)(nil).ResolveCollection("baseline", 1)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(receipt{&limits})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(wireSchema[receipt]())
	if err != nil {
		t.Fatal(err)
	}
	var shape jsonschema.Schema
	if err := json.Unmarshal(body, &shape); err != nil {
		t.Fatal(err)
	}
	check, err := shape.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := check.Validate(doc); err != nil {
		t.Fatal(err)
	}
	object := doc["concurrency"].(map[string]any)
	object["device_timeout"] = 123
	if err := check.Validate(doc); err == nil {
		t.Fatal("non-string device timeout accepted")
	}
}
