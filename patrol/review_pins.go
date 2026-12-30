package patrol

import (
	"encoding/hex"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/operator"
)

type reviewPin struct{ before, after, key string }

// A case pin selects an existing offline pair. Omitted providers stay unread.
// A subject key is scoped to this caller and has no independent read authority.
func (o reviewOptions) caseScope(cases []ReviewCase, sources []Provider) ([]Provider, []string, map[string][]reviewPin, error) {
	if o.Case == "" && len(o.Pins) == 0 {
		return sources, nil, nil, nil
	}
	n := slices.IndexFunc(cases, func(c ReviewCase) bool { return c.Name == o.Case })
	if n < 0 || o.Module != "" || o.Before != "" || o.After != "" || o.SubjectKey != "" && len(o.Pins) > 0 {
		return nil, nil, nil, operator.ErrArguments
	}
	spec := cases[n]
	if len(o.Pins) > 6 {
		return nil, nil, nil, operator.ErrArguments
	}
	pins := make(map[string][]reviewPin)
	for _, raw := range o.Pins {
		mod, pair, ok := strings.Cut(raw, "=")
		parts := strings.Split(pair, ",")

		if !ok || !slices.Contains(spec.Sources, mod) || len(parts) != 3 || parts[0] == parts[1] || parts[0] == "" || parts[1] == "" || len(parts[0]) > 160 || len(parts[1]) > 160 {
			return nil, nil, nil, operator.ErrArguments
		}
		key := parts[2]
		if _, err := hex.DecodeString(key); err != nil || len(key) != 64 || strings.ToLower(key) != key {
			return nil, nil, nil, operator.ErrArguments
		}
		if slices.ContainsFunc(pins[mod], func(p reviewPin) bool { return p.key == key }) {
			return nil, nil, nil, operator.ErrArguments
		}
		pins[mod] = append(pins[mod], reviewPin{parts[0], parts[1], key})
	}
	selected := slices.DeleteFunc(slices.Clone(sources), func(p Provider) bool {
		_, pinned := pins[p.Module]
		return !slices.Contains(spec.Sources, p.Module) || len(pins) > 0 && !pinned
	})
	return selected, spec.Steps, pins, nil
}
