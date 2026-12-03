package operator

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
				usage = append(usage, marker, shellWord(value))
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
	renderUsage := len(flags) > 0 || (len(replacements) > 0 && op.Usage == strings.Join(op.Route, " "))
	for j, word := range route {
		// The bound environment is literal even if its name matches a placeholder.
		if j > 0 && op.Route[j-1] == "--environment" {
			continue
		}
		if value, ok := replacements[word]; ok {
			route[j] = value
		}
	}
	op.Route = slices.Insert(route, i, flags...)
	if !renderUsage {
		op.Usage = strings.NewReplacer(usage...).Replace(op.Usage)
	} else {
		words := make([]string, len(op.Route))
		for j, word := range op.Route {
			words[j] = shellWord(word)
		}
		op.Usage = strings.Join(words, " ")
	}
	return Handoff(op)
}

func appendFlags(flags []string, name string, value any) []string {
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

var plainWord = regexp.MustCompile(`^[a-zA-Z0-9_@%+=:,./-]+$`)

func shellWord(value string) string {
	if plainWord.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
