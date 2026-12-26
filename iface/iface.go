package iface

import (
	"fmt"
	"regexp"
	"strings"
)

// Family declares spellings of a port prefix. Pattern is a regular expression
// matching the prefix only. An empty Long keeps the input spelling.
type Family struct {
	Pattern string
	Stem    string
	Short   string
	Long    string
}

type family struct {
	re                *regexp.Regexp
	stem, short, long string
}

// Names is an immutable ordered set of spelling rules. Its zero value
// recognizes no aliases and compares trimmed names ignoring case.
type Names struct{ families []family }

// NewNames compiles port prefixes. The first matching family wins.
func NewNames(entries ...Family) (Names, error) {
	n := Names{families: make([]family, 0, len(entries))}
	for i, f := range entries {
		if f.Pattern == "" || f.Stem == "" || f.Short == "" {
			return Names{}, fmt.Errorf("iface: incomplete family %d", i)
		}
		re, err := regexp.Compile(`(?i)^(?:` + f.Pattern + `)\s*([0-9].*)$`)
		if err != nil {
			return Names{}, fmt.Errorf("iface: family %d: %w", i, err)
		}
		if re.NumSubexp() != 1 {
			return Names{}, fmt.Errorf("iface: unexpected capture in family %d", i)
		}
		n.families = append(n.families, family{re: re, stem: strings.ToLower(f.Stem), short: f.Short, long: f.Long})
	}
	return n, nil
}

// Known reports whether name belongs to a recognized family.
func (n Names) Known(name string) bool {
	_, _, ok := n.split(name)
	return ok
}

// Key returns the case-insensitive comparison key of name.
func (n Names) Key(name string) string {
	f, rest, _ := n.split(name)
	return f.stem + strings.ToLower(rest)
}

// Equal reports whether a and b name the same interface.
func (n Names) Equal(a, b string) bool { return n.Key(a) == n.Key(b) }

// Short returns the conventional abbreviation of name.
func (n Names) Short(name string) string {
	f, rest, _ := n.split(name)
	return f.short + rest
}

// Long returns the full name accepted by configuration commands.
func (n Names) Long(name string) string {
	f, rest, ok := n.split(name)
	if !ok || f.long == "" {
		return strings.TrimSpace(name)
	}
	return f.long + rest
}

func (n Names) split(name string) (family, string, bool) {
	name = strings.TrimSpace(name)
	for _, f := range n.families {
		if m := f.re.FindStringSubmatch(name); m != nil {
			return f, m[1], true
		}
	}
	return family{}, name, false
}

var safe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.:/-]*$`)

// Safe reports whether name may be placed in an interface command: a
// letter followed by letters, digits and ". : / -".
func Safe(name string) bool { return safe.MatchString(name) }
