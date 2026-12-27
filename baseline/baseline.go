package baseline

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/drift"
	"github.com/gatework/netops/v2/parse"
)

// Setting is the expected value set of one keyed setting, such as
// "ntp.servers". A single-valued setting has one value. With Exclusive,
// observed values outside the set are deviations too.
type Setting struct {
	Values    []string `yaml:"values" json:"values"`
	Exclusive bool     `yaml:"exclusive,omitempty" json:"exclusive,omitempty"`
}

// Rule is a text compliance requirement on a configuration. Within every
// block whose path matches Section (one regular expression per level,
// empty for the top level), each Require pattern must match at least one
// command and no Forbid pattern may match any command.
type Rule struct {
	ID       string   `yaml:"id" json:"id"`
	Title    string   `yaml:"title" json:"title"`
	Section  []string `yaml:"section,omitempty" json:"section,omitempty"`
	Require  []string `yaml:"require,omitempty" json:"require,omitempty"`
	Forbid   []string `yaml:"forbid,omitempty" json:"forbid,omitempty"`
	Severity string   `yaml:"severity,omitempty" json:"severity,omitempty"`

	section []*regexp.Regexp
	require []*regexp.Regexp
	forbid  []*regexp.Regexp
}

// Layer is one level of a profile.
type Layer struct {
	Settings map[string]Setting `yaml:"settings,omitempty" json:"settings,omitempty"`
	Rules    []Rule             `yaml:"rules,omitempty" json:"rules,omitempty"`
}

// Spec declares a layered baseline. Layers apply from general to specific:
// Default, then the device's role, its site, and finally "site/role". A
// more specific layer replaces settings and rules with the same key or ID.
type Spec struct {
	Default   Layer            `yaml:"default" json:"default"`
	Roles     map[string]Layer `yaml:"roles,omitempty" json:"roles,omitempty"`
	Sites     map[string]Layer `yaml:"sites,omitempty" json:"sites,omitempty"`
	SiteRoles map[string]Layer `yaml:"site_roles,omitempty" json:"site_roles,omitempty"`
}

// Profile owns validated rules and their compiled patterns.
type Profile struct{ spec *Spec }

// Compile freezes a declarative baseline. All regexps are compiled eagerly.
func Compile(spec Spec) (Profile, error) {
	s := spec.clone()
	if err := compileProfile(&s); err != nil {
		return Profile{}, err
	}
	return Profile{spec: &s}, nil
}

func (s Spec) clone() Spec {
	cloneLayers := func(m map[string]Layer) map[string]Layer {
		out := maps.Clone(m)
		for k, v := range m {
			out[k] = v.clone()
		}
		return out
	}
	return Spec{s.Default.clone(), cloneLayers(s.Roles), cloneLayers(s.Sites), cloneLayers(s.SiteRoles)}
}

func (l Layer) clone() Layer {
	l.Settings = maps.Clone(l.Settings)
	for k, v := range l.Settings {
		v.Values = slices.Clone(v.Values)
		l.Settings[k] = v
	}
	l.Rules = slices.Clone(l.Rules)
	for i := range l.Rules {
		r := &l.Rules[i]
		r.Section = slices.Clone(r.Section)
		r.Require = slices.Clone(r.Require)
		r.Forbid = slices.Clone(r.Forbid)
	}
	return l
}

// DefaultRules returns an independent copy of the default rule declarations.
func (p Profile) DefaultRules() []Rule {
	if p.spec == nil {
		return nil
	}
	return p.spec.Default.clone().Rules
}

// MarshalJSON serializes the declarations, never runtime regexps.
func (p Profile) MarshalJSON() ([]byte, error) {
	if p.spec == nil {
		return nil, errors.New("baseline: uncompiled profile")
	}
	return json.Marshal(p.spec)
}

// UnmarshalJSON validates and recompiles a complete declaration before replacing p.
func (p *Profile) UnmarshalJSON(body []byte) error {
	var s Spec
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if bytes.Equal(bytes.TrimSpace(body), []byte("null")) || !json.Valid(body) {
		return errors.New("baseline: invalid document")
	}
	if err := dec.Decode(&s); err != nil {
		return fmt.Errorf("baseline: decode: %w", err)
	}
	next, err := Compile(s)
	if err != nil {
		return err
	}
	*p = next
	return nil
}

// Decode parses a YAML profile strictly and compiles its patterns.
func Decode(body []byte) (Profile, error) {
	var p Spec
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return Profile{}, fmt.Errorf("baseline: decode: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Profile{}, errors.New("baseline: trailing document")
	}
	return Compile(p)
}

func (l Layer) compile() error {
	seen := map[string]bool{}
	for i := range l.Rules {
		r := &l.Rules[i]
		if r.ID == "" || seen[r.ID] {
			return fmt.Errorf("rule %d: missing or duplicate id %q", i, r.ID)
		}
		seen[r.ID] = true
		if r.Severity != "" {
			if _, err := assess.ParseSeverity(r.Severity); err != nil {
				return fmt.Errorf("rule %s: %w", r.ID, err)
			}
		}
		var err error
		if r.section, err = compileAll(r.Section); err != nil {
			return fmt.Errorf("rule %s: %w", r.ID, err)
		}
		if r.require, err = compileAll(r.Require); err != nil {
			return fmt.Errorf("rule %s: %w", r.ID, err)
		}
		if r.forbid, err = compileAll(r.Forbid); err != nil {
			return fmt.Errorf("rule %s: %w", r.ID, err)
		}
	}
	return nil
}

func compileAll(exprs []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, len(exprs))
	for i, e := range exprs {
		re, err := regexp.Compile(e)
		if err != nil {
			return nil, fmt.Errorf("pattern %q: %w", e, err)
		}
		out[i] = re
	}
	return out, nil
}

// Resolved is the effective baseline for one device.
type Resolved struct{ layer Layer }

// Rules returns the effective rules in ID order.
func (r Resolved) Rules() []Rule { return r.layer.clone().Rules }

// Settings returns the effective settings keyed by name.
func (r Resolved) Settings() map[string]Setting { return r.layer.clone().Settings }

// Resolve applies the layers that match d.
func (p Profile) Resolve(d device.Device) (Resolved, error) {
	spec := p.spec
	if spec == nil {
		return Resolved{}, errors.New("baseline: uncompiled profile")
	}
	r := Layer{Settings: map[string]Setting{}}
	rules := map[string]Rule{}
	apply := func(l Layer) {
		maps.Copy(r.Settings, l.Settings)
		for _, rule := range l.Rules {
			rules[rule.ID] = rule
		}
	}
	apply(spec.Default)
	if l, ok := spec.Roles[d.Role]; ok && d.Role != "" {
		apply(l)
	}
	if l, ok := spec.Sites[d.Site]; ok && d.Site != "" {
		apply(l)
	}
	if l, ok := spec.SiteRoles[d.Site+"/"+d.Role]; ok && d.Site != "" && d.Role != "" {
		apply(l)
	}
	for _, id := range slices.Sorted(maps.Keys(rules)) {
		r.Rules = append(r.Rules, rules[id])
	}
	return Resolved{layer: r}, nil
}

func compileProfile(p *Spec) error {
	layers := []*Layer{&p.Default}
	for _, m := range []map[string]Layer{p.Roles, p.Sites, p.SiteRoles} {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			l := m[k]
			if err := l.compile(); err != nil {
				return fmt.Errorf("baseline: layer %s: %w", k, err)
			}
			m[k] = l
		}
	}
	for _, l := range layers {
		if err := l.compile(); err != nil {
			return fmt.Errorf("baseline: default layer: %w", err)
		}
	}
	return nil
}

// CheckSettings compares observed setting values with the baseline.
// Settings missing from observed are reported as missing; render masks
// values for display.
func (r Resolved) CheckSettings(subject assess.Subject, observed map[string][]string, render func(key, value string) string) []drift.Deviation {
	var out []drift.Deviation
	for _, key := range slices.Sorted(maps.Keys(r.layer.Settings)) {
		s := r.layer.Settings[key]
		out = append(out, drift.Keys(drift.SourceBaseline, subject, key, s.Values, observed[key], s.Exclusive,
			func(v string) string { return render(key, v) })...)
	}
	return out
}

// Violation is one failed compliance rule.
type Violation struct {
	Rule    string
	Title   string
	Block   []string // path of the offending block, empty for the top level
	Kind    drift.Kind
	Pattern string
	Line    int // offending line for a forbidden match; the block line otherwise
	Text    string
}

// CheckConfig applies the compliance rules to a parsed configuration.
// Forbidden commands are reported with their masked text.
func (r Resolved) CheckConfig(doc *config.Document) []Violation {
	var out []Violation
	for _, rule := range r.layer.Rules {
		for _, blk := range blocks(doc.Root(), rule.section) {
			out = append(out, rule.check(doc, blk)...)
		}
	}
	return out
}

func (rule Rule) check(doc *config.Document, blk *parse.Node) []Violation {
	var out []Violation
	seq := blk.Children()
	if len(rule.section) == 0 {
		seq = blk.Walk()
	}
	lines := slices.Collect(seq)
	dialect := doc.Dialect()
	path := dialect.MaskPath(blk.Path())
	for i, re := range rule.require {
		if !slices.ContainsFunc(lines, func(n *parse.Node) bool { return re.MatchString(n.Text()) }) {
			out = append(out, Violation{Rule: rule.ID, Title: rule.Title, Block: path, Kind: drift.KindMissing,
				Pattern: rule.Require[i], Line: blk.Line().Number})
		}
	}
	for i, re := range rule.forbid {
		for _, n := range lines {
			if re.MatchString(n.Text()) {
				out = append(out, Violation{Rule: rule.ID, Title: rule.Title, Block: path, Kind: drift.KindUnexpected,
					Pattern: rule.Forbid[i], Line: n.Line().Number, Text: dialect.MaskAt(n.Parent().Path(), n.Text())})
			}
		}
	}
	return out
}

// blocks returns the nodes whose path matches section level by level; an
// empty section yields the root.
func blocks(root *parse.Node, section []*regexp.Regexp) []*parse.Node {
	cur := []*parse.Node{root}
	for _, re := range section {
		var next []*parse.Node
		for _, n := range cur {
			for c := range n.Children() {
				if re.MatchString(c.Text()) {
					next = append(next, c)
				}
			}
		}
		cur = next
	}
	return cur
}

// Derive proposes a single-layer baseline from peers: each setting whose
// values agree on at least quorum of the devices becomes expected.
// observed maps device ID to its settings. The result is deterministic.
func Derive(observed map[string]map[string][]string, quorum float64) Layer {
	keys := map[string]bool{}
	for _, s := range observed {
		for k := range s {
			keys[k] = true
		}
	}
	l := Layer{Settings: map[string]Setting{}}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		members := make([]drift.Member[[]string], 0, len(observed))
		for _, id := range slices.Sorted(maps.Keys(observed)) {
			v := slices.Clone(observed[id][k])
			slices.Sort(v)
			members = append(members, drift.Member[[]string]{ID: id, Value: v})
		}
		a := drift.Consensus(members, func(v []string) string { return strings.Join(v, "\x00") }, quorum)
		if a.Reached && len(a.Value) > 0 {
			l.Settings[k] = Setting{Values: a.Value}
		}
	}
	return l
}
