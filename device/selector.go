package device

import (
	"fmt"
	"net/netip"
	"path"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/set/ipset"
)

// Selector picks devices matching an inclusion clause and no exclusion clause.
// With no inclusions, every inventory device is a candidate. In each clause,
// terms sharing a field are alternatives and different fields must all match.
//
// A clause accepts management IPs, CIDRs and inclusive ranges, bare hostname
// substrings or globs, hostname= for a whole hostname, and id=, vendor=,
// model=, platform=, site=, role= and label:key=value. Separate terms with
// commas or whitespace. Each repeated flag supplies an alternative clause.
type Selector struct {
	include, exclude []clause
	sites            [][]string
	platformKey      func(string) string
}

type clause []term

type term struct {
	key, value string
	address    ipset.Range
}

var attributeKeys = []string{"id", "hostname", "role", "site", "platform", "vendor", "model"}

// ParseSelector creates an inclusion-only selector. Empty expressions retain
// their historical meaning of no constraint.
func ParseSelector(exprs ...string) (Selector, error) {
	clauses, err := parseClauses(exprs, true)
	return Selector{include: clauses}, err
}

// ParseSelection builds a selector from repeated --select and --exclude values.
// A supplied empty clause is an error; nil lists select the whole inventory.
func ParseSelection(include, exclude []string) (Selector, error) {
	positive, err := parseClauses(include, false)
	if err != nil {
		return Selector{}, fmt.Errorf("--select: %w", err)
	}
	negative, err := parseClauses(exclude, false)
	if err != nil {
		return Selector{}, fmt.Errorf("--exclude: %w", err)
	}
	return Selector{include: positive, exclude: negative}, nil
}

func parseClauses(exprs []string, ignoreEmpty bool) ([]clause, error) {
	var clauses []clause
	for _, expr := range exprs {
		fields := strings.FieldsFunc(expr, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' })
		if len(fields) == 0 {
			if ignoreEmpty {
				continue
			}
			return nil, fmt.Errorf("设备选择条件不能为空")
		}
		c := make(clause, 0, len(fields))
		for _, f := range fields {
			t, err := parseTerm(f)
			if err != nil {
				return nil, err
			}
			c = append(c, t)
		}
		clauses = append(clauses, c)
	}
	return clauses, nil
}

func parseTerm(f string) (term, error) {
	k, v, keyed := strings.Cut(f, "=")
	if !keyed {
		k, v = "name", f
		if looksLikeAddress(f) {
			k = "ip"
		}
	}
	if v == "" {
		return term{}, fmt.Errorf("选择条件 %q 缺少取值", f)
	}
	t := term{key: k, value: v}
	switch {
	case k == "ip":
		span, err := ParseAddressRange(v)
		t.address = span
		return t, err
	case strings.HasPrefix(k, "label:"):
		if !labelPattern.MatchString(strings.TrimPrefix(k, "label:")) {
			return term{}, fmt.Errorf("选择条件 %q 的标签键无效", f)
		}
	case k == "name" && !keyed, slices.Contains(attributeKeys, k):
		if t.isPatternField() {
			if _, err := path.Match(v, ""); err != nil {
				return term{}, fmt.Errorf("选择条件 %q 的通配符无效", f)
			}
		}
	default:
		return term{}, fmt.Errorf("未知设备选择字段 %q", k)
	}
	return t, nil
}

// A bad address constraint must never turn into a hostname exclusion.
func looksLikeAddress(s string) bool {
	if strings.ContainsAny(s, ":/") {
		return true
	}
	left, _, _ := strings.Cut(s, "-")
	return strings.Contains(left, ".") && strings.Trim(left, ".0123456789") == ""
}

// Empty reports whether the selector has no constraints.
func (s Selector) Empty() bool {
	return len(s.include) == 0 && len(s.exclude) == 0 && len(s.sites) == 0
}

// WithSites narrows a selector to the named inventory sites. Site names
// are literal, never selector expressions. Each call adds an intersection
// with all existing constraints, including previous calls to WithSites.
// An empty list matches no devices.
func (s Selector) WithSites(sites ...string) Selector {
	s.sites = append(slices.Clip(s.sites), slices.Clone(sites))
	return s
}

// WithPlatformKey uses an application-provided platform equivalence for
// platform terms, leaving recorded identities and all other fields intact.
func (s Selector) WithPlatformKey(key func(string) string) Selector {
	s.platformKey = key
	return s
}

// Match reports whether the device is in the selected set.
func (s Selector) Match(d Device) bool { return s.MatchNames(d) }

// MatchNames also checks names recorded for the same device, such as a stored
// prompt hostname. A match on any excluded name vetoes the whole device.
func (s Selector) MatchNames(d Device, aliases ...string) bool {
	match := func(c clause) bool { return c.match(d, aliases, false, s.platformKey) }
	return s.matchesSites(d.Site) && (len(s.include) == 0 || slices.ContainsFunc(s.include, match)) && !s.Excludes(d, aliases...)
}

// Excludes reports an explicitly matched exclusion, using the known identity and aliases.
func (s Selector) Excludes(d Device, aliases ...string) bool {
	return slices.ContainsFunc(s.exclude, func(c clause) bool { return c.match(d, aliases, false, s.platformKey) })
}

// MayMatchAddress rules out device directories using just their management address.
func (s Selector) MayMatchAddress(addr netip.Addr) bool {
	return s.MayMatchKnown(Device{Mgmt: addr})
}

// MayMatchKnown prefilters before opening device evidence. Unavailable attributes
// and further hostname aliases can still satisfy an inclusion. Only an exclusion
// positively established from this identity can discard it.
func (s Selector) MayMatchKnown(d Device, aliases ...string) bool {
	match := func(c clause) bool { return c.match(d, aliases, true, s.platformKey) }
	return (d.Site == "" || s.matchesSites(d.Site)) && (len(s.include) == 0 || slices.ContainsFunc(s.include, match)) && !s.Excludes(d, aliases...)
}

// String describes the inclusion and exclusion clauses.
func (s Selector) String() string {
	positive := listClauses(s.include)
	for _, group := range s.sites {
		if positive != "" {
			positive = "(" + positive + ") 且 "
		}
		positive += fmt.Sprintf("site∈%q", group)
	}
	if len(s.exclude) == 0 {
		return positive
	}
	if positive == "" {
		positive = "*"
	}
	return positive + " 除外 " + listClauses(s.exclude)
}

func (s Selector) matchesSites(site string) bool {
	for _, allowed := range s.sites {
		if site == "" || !slices.Contains(allowed, site) {
			return false
		}
	}
	return true
}

func listClauses(clauses []clause) string {
	parts := make([]string, len(clauses))
	for i, c := range clauses {
		terms := make([]string, len(c))
		for j, t := range c {
			if t.key == "ip" || t.key == "name" {
				terms[j] = t.value
			} else {
				terms[j] = t.key + "=" + t.value
			}
		}
		parts[i] = strings.Join(terms, ",")
	}
	return strings.Join(parts, " | ")
}

func (c clause) match(d Device, aliases []string, partial bool, platformKey func(string) string) bool {
	groups := map[string]bool{}
	for _, t := range c {
		key := t.key
		if key == "hostname" {
			key = "name"
		}
		groups[key] = groups[key] || t.match(d, aliases, partial, platformKey)
	}
	for _, matched := range groups {
		if !matched {
			return false
		}
	}
	return true
}

func (t term) isPatternField() bool {
	switch t.key {
	case "name", "hostname", "model", "vendor":
		return true
	default:
		return false
	}
}

func (t term) matchesText(value string) bool {
	if value == "" {
		return false
	}
	value, pattern := strings.ToLower(value), strings.ToLower(t.value)
	if strings.ContainsAny(pattern, "*?[") {
		matched, _ := path.Match(pattern, value)
		return matched
	}
	if t.key == "name" {
		return strings.Contains(value, pattern)
	}
	return value == pattern
}

func (t term) match(d Device, aliases []string, partial bool, platformKey func(string) string) bool {
	var value string
	switch t.key {
	case "ip":
		return partial && !d.Mgmt.IsValid() || t.address.Contains(d.Mgmt.Unmap())
	case "name", "hostname":
		return partial || t.matchesText(d.Name) || slices.ContainsFunc(aliases, t.matchesText)
	case "id":
		value = d.ID
	case "role":
		value = d.Role
	case "site":
		value = d.Site
	case "platform":
		value = d.Platform
	case "vendor":
		value = d.Vendor
	case "model":
		value = d.Model
	default:
		value = d.Labels[strings.TrimPrefix(t.key, "label:")]
	}
	if partial && value == "" {
		return true
	}
	if t.key == "vendor" || t.key == "model" {
		return t.matchesText(value)
	}
	if t.key == "platform" && platformKey != nil {
		return platformKey(value) == platformKey(t.value)
	}
	return value == t.value
}
