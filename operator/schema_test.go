package operator

import (
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestNilMapThroughSchemaComposition(t *testing.T) {
	value := &jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "integer"}}
	key := &jsonschema.Schema{Ref: "#/$defs/counters"}
	shape := &jsonschema.Schema{
		Defs: map[string]*jsonschema.Schema{"counters": value}, Type: "array",
		Items: &jsonschema.Schema{OneOf: []*jsonschema.Schema{
			key,
			{Type: "array", Items: &jsonschema.Schema{Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "string"}}},
		}},
	}
	allowNilMaps(shape)
	compiled, err := shape.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	valid := []any{nil, map[string]any{"received": 2}, []any{nil, map[string]any{"region": "lab"}}}
	if err := compiled.Validate(valid); err != nil {
		t.Fatal(err)
	}
	if err := compiled.Validate([]any{map[string]any{"received": "invalid"}}); err == nil {
		t.Fatal("invalid referenced map value accepted")
	}
}
