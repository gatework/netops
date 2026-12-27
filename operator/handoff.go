package operator

import (
	"fmt"
	"maps"

	"slices"
	"strconv"
	"strings"

	"github.com/gatework/netops/v2/term"
)

// HandoffWithArguments builds the CLI argument vector from declared flags and placeholders. No
// provider handler runs when a client asks for an operator-only action.
func HandoffWithArguments(op Operation, args map[string]any) map[string]any {
	properties, _ := op.InputSchema["properties"].(map[string]any)
	replacements := make(map[string]string)
	var flags, usage []string
	for _, key := range slices.Sorted(maps.Keys(args)) {
		field, _ := properties[key].(map[string]any)
		if marker, _ := field["x-gatework-cli-placeholder"].(string); marker != "" {
			if value, ok := args[key].(string); ok {
				replacements[marker] = value
				usage = append(usage, marker, term.ShellCommand([]string{value}))
			}
		}
		if name, _ := field["x-gatework-cli-flag"].(string); name != "" {
			flags = appendFlags(flags, name, args[key])
		}
	}
	route := slices.Clone(op.Route)
	i := slices.Index(route, "--")
	if i < 0 {
		i = len(route)
	}
	tail, missing := op.handoffTail(args)
	for _, key := range slices.Sorted(maps.Keys(properties)) {
		field, _ := properties[key].(map[string]any)
		if marker, _ := field["x-gatework-cli-placeholder"].(string); marker != "" && slices.Contains(op.Route, marker) && args[key] == nil {
			missing = append(missing, key)
		}
	}
	renderUsage := len(tail) > 0 || len(flags) > 0 || (len(replacements) > 0 && op.Usage == strings.Join(op.Route, " "))
	for j, word := range route {
		// The bound environment is literal even if its name matches a placeholder.
		if j > 0 && op.Route[j-1] == "--environment" {
			if _, collision := replacements[word]; collision {
				// A custom usage may include this environment alongside other placeholders.
				literal := "--environment " + word
				usage = append([]string{literal, literal}, usage...)
			}
			continue
		}
		if value, ok := replacements[word]; ok {
			route[j] = value
		}
	}
	op.Route = slices.Insert(route, i, flags...)
	if len(tail) > 0 {
		op.Route = append(op.Route, "--")
		op.Route = append(op.Route, tail...)
	}
	if !renderUsage {
		op.Usage = strings.NewReplacer(usage...).Replace(op.Usage)
	} else {
		op.Usage = term.ShellCommand(op.Route)
	}
	doc := Handoff(op)
	if len(missing) > 0 {
		value, _ := doc["result"].(map[string]any)
		value["missing_inputs"] = missing
	}
	return doc
}

func appendFlags(flags []string, name string, value any) []string {
	if values, ok := value.([]int64); ok {
		for _, item := range values {
			flags = append(flags, "--"+name+"="+strconv.FormatInt(item, 10))
		}
		return flags
	}
	if values, ok := value.([]string); ok {
		for _, item := range values {
			flags = append(flags, "--"+name+"="+item)
		}
		return flags
	}
	if values, ok := value.([]any); ok {
		for _, item := range values {
			flags = append(flags, "--"+name+"="+flagValue(item))
		}
		return flags
	}
	return append(flags, "--"+name+"="+flagValue(value))
}

func flagValue(v any) string {
	if n, ok := v.(float64); ok {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}
