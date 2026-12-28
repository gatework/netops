package operator

import (
	"encoding"
	"encoding/json"
	"maps"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/gatework/netops/v2/bootstrap"
)

// WithResultSchema describes a task's JSON result and the standard envelope.
// Tasks may return null when the caller cannot obtain a domain result.
func WithResultSchema(shape map[string]any) map[string]any {
	return resultSchema(cloneJSONObject(shape))
}

func resultSchema(shape map[string]any) map[string]any {
	envelope := ResultSchema()
	if defs, ok := shape["$defs"]; ok {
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
	return resultSchema(wireSchema[T]())
}

func wireSchema[T any]() map[string]any {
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
	return shape
}

// Copy JSON trees without changing the concrete types used by declarations
// and native arguments. In particular, diagnostics expect required to be []string.
func cloneJSONObject(src map[string]any) map[string]any {
	dst := maps.Clone(src)
	for key, value := range src {
		dst[key] = cloneJSONValue(value)
	}
	return dst
}

func cloneJSONValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return cloneJSONObject(v)
	case map[string]string:
		return maps.Clone(v)
	case []any:
		list := slices.Clone(v)
		for i, item := range v {
			list[i] = cloneJSONValue(item)
		}
		return list
	case []string:
		return slices.Clone(v)
	case []map[string]any:
		list := slices.Clone(v)
		for i, item := range v {
			list[i] = cloneJSONObject(item)
		}
		return list
	case json.RawMessage:
		return slices.Clone(v)
	default:
		return v
	}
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
		if t == reflect.TypeFor[bootstrap.ResolvedCollection]() {
			schema, err := jsonschema.For[bootstrap.CollectionJSON](nil)
			if err != nil {
				panic(err)
			}
			types[t] = schema
			return
		}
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

// WithResultVersions binds a provider's envelope to its public operation ID.
// Use more than one version only when an input variant changes the result.
func (op Operation) WithResultVersions(versions ...int) Operation {
	if op.declarationErr != nil {
		return op
	}
	fields, ok := op.OutputSchema["properties"].(map[string]any)
	if !ok || len(versions) == 0 || op.ID == "" {
		op.declarationErr = ErrResult
		return op
	}
	allowed := make([]any, 0, len(versions))
	for _, v := range versions {
		if v < 1 || slices.Contains(allowed, any(v)) {
			op.declarationErr = ErrResult
			return op
		}
		allowed = append(allowed, v)
	}
	op.OutputSchema = maps.Clone(op.OutputSchema)
	fields = maps.Clone(fields)
	op.OutputSchema["properties"] = fields
	fields["operation"] = map[string]any{"type": "string", "const": op.ID}
	version := map[string]any{"type": "integer"}
	if len(allowed) == 1 {
		version["const"] = allowed[0]
	} else {
		version["enum"] = allowed
	}
	fields["result_version"] = version
	return op
}
