package operator

import (
	"encoding"
	"encoding/json"
	"maps"
	"net"
	"net/netip"
	"reflect"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// WithResultSchema describes a task's JSON result and the standard envelope.
// Tasks may return null when the caller cannot obtain a domain result.
func WithResultSchema(shape map[string]any) map[string]any {
	envelope := ResultSchema()
	if defs, ok := shape["$defs"]; ok {
		shape = maps.Clone(shape)
		delete(shape, "$defs")
		envelope["$defs"] = defs
	}
	fields, _ := envelope["properties"].(map[string]any)
	fields["result"] = map[string]any{"anyOf": []any{shape, map[string]any{"type": "null"}}}
	return envelope
}

// ResultSchemaFor derives a result contract from a Go JSON wire type. Types
// with custom JSON encodings should supply their wire type or WithResultSchema.
func ResultSchemaFor[T any]() map[string]any {
	schema, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: wireTypes(reflect.TypeFor[T]())})
	if err != nil {
		panic(err)
	}
	allowNilMaps(schema)
	doc, err := json.Marshal(schema)
	if err != nil {
		panic(err)
	}
	var shape map[string]any
	if err := json.Unmarshal(doc, &shape); err != nil {
		panic(err)
	}
	return WithResultSchema(shape)
}

// encoding/json emits null for a nil map. The inferred schema distinguishes
// maps by their value schema; structs have additionalProperties set to false.
func allowNilMaps(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	if values := s.AdditionalProperties; values != nil && values.Not == nil {
		if s.Type == "object" {
			s.Type = ""
			s.Types = []string{"object", "null"}
		}
		allowNilMaps(values)
	}
	for _, group := range []map[string]*jsonschema.Schema{s.Properties, s.Defs, s.Definitions} {
		for _, child := range group {
			allowNilMaps(child)
		}
	}
	for _, group := range [][]*jsonschema.Schema{s.AllOf, s.AnyOf, s.OneOf, s.PrefixItems} {
		for _, child := range group {
			allowNilMaps(child)
		}
	}
	allowNilMaps(s.Items)
}

// Standard text-encoded values are strings even when the Go representation
// is a struct or an array. Preserve explicitly defined JSON encodings.
func wireTypes(root reflect.Type) map[reflect.Type]*jsonschema.Schema {
	textType := reflect.TypeFor[encoding.TextMarshaler]()
	jsonType := reflect.TypeFor[json.Marshaler]()
	stringType := &jsonschema.Schema{Type: "string"}
	types := map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[netip.Addr](): stringType, reflect.TypeFor[netip.Prefix](): stringType,
		reflect.TypeFor[netip.AddrPort](): stringType, reflect.TypeFor[time.Time](): stringType,
		reflect.TypeFor[net.IP](): stringType, reflect.TypeFor[json.RawMessage](): {},
	}
	seen := map[reflect.Type]bool{}
	var visit func(reflect.Type)
	visit = func(t reflect.Type) {
		if seen[t] || types[t] != nil {
			return
		}
		seen[t] = true
		if t.Implements(textType) && !t.Implements(jsonType) {
			types[t] = stringType
			return
		}
		switch t.Kind() { //nolint:exhaustive // Only composite kinds have component types.
		case reflect.Array, reflect.Map, reflect.Pointer, reflect.Slice:
			visit(t.Elem())
		case reflect.Struct:
			for f := range t.Fields() {
				if f.IsExported() && f.Tag.Get("json") != "-" {
					visit(f.Type)
				}
			}
		}
	}
	visit(root)
	return types
}

// HandoffSchema describes the argv and display usage returned to a human.
func HandoffSchema() map[string]any {
	return ResultSchemaFor[struct {
		CLI     []string `json:"cli"`
		Usage   string   `json:"usage"`
		Missing []string `json:"missing_inputs,omitempty"`
	}]()
}
