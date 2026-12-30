package operator

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/gatework/netops/v2/term"
)

// RevisionChanged signals that a client must restart its paged query.
// Avoid echoing either the stale or the replacement revision.
func RevisionChanged() error {
	return term.WithIssue(ErrArguments, term.Issue{Code: "revision_changed", Field: "revision"})
}

func argumentIssue(field, reason string) error {
	return term.WithIssue(ErrArguments, term.Issue{Code: "invalid_arguments", Field: field, Reason: reason})
}

// ErrorIssue returns a diagnostic safe for a public transport without including
// provider errors, raw argument values or undeclared property names.
func ErrorIssue(err error) term.Issue {
	if i, ok := term.IssueOf(err); ok {
		return i
	}
	switch {
	case errors.Is(err, ErrArguments):
		return term.Issue{Code: "invalid_arguments", Reason: "constraint"}
	case errors.Is(err, ErrDenied):
		return term.Issue{Code: "permission_denied"}
	case errors.Is(err, ErrNotFound):
		return term.Issue{Code: "unknown_operation"}
	case errors.Is(err, ErrResult):
		return term.Issue{Code: "invalid_result"}
	default:
		return term.Issue{Code: "operation_failed"}
	}
}

// ValidateArguments checks an operation's input without grants, execution or side effects.
func (r *Registry) ValidateArguments(id string, args map[string]any) error {
	op, ok := r.lookup(id)
	if !ok {
		return ErrNotFound
	}
	if args == nil {
		args = map[string]any{}
	}
	if wireValid(r.input[id], args) {
		return nil
	}
	return invalidArguments(op.InputSchema, args)
}

func invalidArguments(schema, args map[string]any) error {
	fields, _ := schema["properties"].(map[string]any)
	for key := range args {
		if _, ok := fields[key]; !ok {
			return argumentIssue("", "unknown_field")
		}
	}
	required, _ := schema["required"].([]string)
	for _, key := range required {
		if _, ok := args[key]; !ok {
			return argumentIssue(key, "required")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(args)) {
		part := map[string]any{"type": "object", "properties": map[string]any{key: fields[key]}}
		if defs, ok := schema["$defs"]; ok {
			part["$defs"] = defs
		}
		sc, err := resolve(part)
		if err == nil && !wireValid(sc, map[string]any{key: args[key]}) {
			return argumentIssue(key, "invalid_value")
		}
	}
	// The compiled schema already rejected the request. Explain a missing
	// companion without reflecting any user-provided field names or values.
	if field := missingCompanion(schema, fields, args); field != "" {
		return argumentIssue(field, "required")
	}
	// Only name declared inputs. A dependent schema can narrow another
	// property (for example, a table selector) without changing its type.
	dependent, _ := schema["dependentSchemas"].(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(dependent)) {
		if _, present := args[key]; !present {
			continue
		}
		part, ok := dependent[key].(map[string]any)
		if !ok {
			continue
		}
		check := map[string]any{"type": "object", "allOf": []any{part}}
		if defs, ok := schema["$defs"]; ok {
			check["$defs"] = defs
		}
		if sc, err := resolve(check); err == nil && !wireValid(sc, args) {
			return argumentIssue(key, "constraint")
		}
	}
	return argumentIssue("", "constraint")
}

func missingCompanion(schema, fields, args map[string]any) string {
	missing := func(required any) string {
		names, _ := required.([]string)
		for _, name := range names {
			if _, declared := fields[name]; !declared {
				continue
			}
			if _, ok := args[name]; !ok {
				return name
			}
		}
		return ""
	}
	deps, _ := schema["dependentRequired"].(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(deps)) {
		if _, found := args[key]; found {
			if name := missing(deps[key]); name != "" {
				return name
			}
		}
	}
	if condition, ok := schema["if"].(map[string]any); ok {
		test := map[string]any{"type": "object", "allOf": []any{condition}}
		if defs, ok := schema["$defs"]; ok {
			test["$defs"] = defs
		}
		if check, err := resolve(test); err == nil && wireValid(check, args) {
			then, _ := schema["then"].(map[string]any)
			return missing(then["required"])
		}
	}
	return ""
}

// WithSelectorRoute binds a provider's environment, device and dimension selectors to
// a CLI route. It only renders commands. Invocation still uses the provider.
func (op Operation) WithSelectorRoute(route ...string) Operation {
	if len(route) < 2 {
		return op
	}
	props, _ := op.InputSchema["properties"].(map[string]any)
	b := &binding{command: slices.Clone(route[1:]), id: op.ID, fields: map[string]any{}}
	for _, flag := range []boundFlag{{"environment", "string"}, {"select", "stringArray"}, {"exclude", "stringArray"}, {"dimension", "stringArray"}} {
		if field, exists := props[flag.name]; exists {
			b.fields[flag.name] = field
			b.flags = append(b.flags, flag)
		}
	}
	op.Route, op.binding = slices.Clone(route), b
	return op
}

// CommandLine renders the native command used by this descriptor. Inputs must
// match the full operation scope; an unrepresentable filter is an error.
func (op Operation) CommandLine(args map[string]any) ([]string, error) {
	if args == nil {
		args = map[string]any{}
	}
	schema, err := resolve(op.InputSchema)
	if err != nil {
		return nil, err
	}
	if !wireValid(schema, args) {
		return nil, invalidArguments(op.InputSchema, args)
	}
	if op.Effect == "operator_cli" {
		d := HandoffWithArguments(op, args)
		result, _ := d["result"].(map[string]any)
		if missing, ok := result["missing_inputs"].([]string); ok && len(missing) > 0 {
			return nil, argumentIssue(missing[0], "required")
		}
		argv, _ := result["cli"].([]string)
		return argv, nil
	}
	if op.binding == nil || len(op.Route) == 0 {
		return nil, errors.New("operator: native route unavailable")
	}
	argv, err := op.binding.arguments(args)
	if err != nil {
		return nil, err
	}
	return append([]string{op.Route[0]}, argv...), nil
}

// NextAction renders a follow-up for native CLI, aggregate stdio and the
// environment-bound HTTP transport. It never invokes the target operation.
func NextAction(op Operation, args map[string]any) (map[string]any, error) {
	argv, err := op.CommandLine(args)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	httpArgs := maps.Clone(args)
	delete(httpArgs, "environment")
	module, _, _ := strings.Cut(op.ID, ".")
	return map[string]any{"operation": op.ID, "arguments": maps.Clone(args), "cli": argv, "http": map[string]any{"endpoint": "/mcp/" + module, "tool": strings.ReplaceAll(op.ID, ".", "_"), "arguments": httpArgs}}, nil
}

// InputValidator compiles an input contract once for native handlers also
// called without a Registry. It does not confer any operation grants.
func InputValidator(schema map[string]any) func(map[string]any) error {
	schema = cloneJSONObject(schema)
	compile := sync.OnceValues(func() (*jsonschema.Resolved, error) { return resolve(schema) })
	return func(args map[string]any) error {
		validator, err := compile()
		if err != nil {
			return err
		}
		if args == nil {
			args = map[string]any{}
		}
		if !wireValid(validator, args) {
			return invalidArguments(schema, args)
		}
		return nil
	}
}
