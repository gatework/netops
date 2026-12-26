package operator

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
)

// NativeArguments adds provider flags and positional inputs to a validated
// command. It keeps existing operands in order behind a single separator
// and never edits the caller's argument slices.
func NativeArguments(args, flags, operands []string) []string {
	if i := slices.Index(args, "--"); i >= 0 {
		return slices.Concat(args[:i], flags, args[i:], operands)
	}
	if len(operands) == 0 {
		return slices.Concat(args, flags)
	}
	return slices.Concat(args, flags, []string{"--"}, operands)
}

// ArtifactReceipt projects a staged command's result onto public artifact
// references. The provider decides whether to publish the output directory
// and passes its relative reference, or an empty string if unpublished.
func ArtifactReceipt(doc map[string]any, workDir, published string) (map[string]any, error) {
	if workDir == "" {
		return doc, nil
	}
	// Decode before replacing paths. RawMessage values can use different JSON
	// escapes for the same directory, and large counters must stay exact.
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var result map[string]any
	if err := d.Decode(&result); err != nil {
		return nil, err
	}
	paths := strings.NewReplacer(
		filepath.Join(workDir, "in")+string(filepath.Separator), "",
		filepath.Join(workDir, "out"), published,
	)
	return projectPaths(result, paths)
}

func projectPaths(fields map[string]any, paths *strings.Replacer) (map[string]any, error) {
	projected := make(map[string]any, len(fields))
	for key, value := range fields {
		name := paths.Replace(key)
		if _, exists := projected[name]; exists {
			return nil, ErrResult
		}
		next, err := projectedValue(value, paths)
		if err != nil {
			return nil, err
		}
		projected[name] = next
	}
	return projected, nil
}

func projectedValue(value any, paths *strings.Replacer) (any, error) {
	switch v := value.(type) {
	case string:
		return paths.Replace(v), nil
	case map[string]any:
		return projectPaths(v, paths)
	case []any:
		for i, item := range v {
			next, err := projectedValue(item, paths)
			if err != nil {
				return nil, err
			}
			v[i] = next
		}
	}
	return value, nil
}
