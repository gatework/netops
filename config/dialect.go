package config

import (
	"regexp"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/secret"
)

// Dialect describes the configuration syntax of a CLI family. Treat compiled
// expressions as immutable once the dialect is shared.
type Dialect struct {
	// Name identifies the dialect.
	Name string
	// Comments are line prefixes (after indentation) of comment lines.
	Comments []string
	// Separators are whole lines that close every open block, such as "#".
	Separators []string
	// Terminators are whole lines that end a block or the file and carry no
	// configuration, such as "exit", "quit", "return" and "end".
	Terminators []string
	// Volatile matches lines that change without a configuration change.
	// They are left out of the normalized text and the digest.
	Volatile []*regexp.Regexp
	// Sensitive masks the first capture of each match. A nil expression or
	// a match without a nonempty first capture masks the entire line.
	Sensitive []*regexp.Regexp
	// SensitiveBlocks adds context-dependent redaction to document projections.
	SensitiveBlocks []SensitiveBlock
}

// Mask replaces the secret values in line with secret.Mask.
func (d Dialect) Mask(line string) string {
	for _, re := range d.Sensitive {
		line = maskGroup(re, line)
	}
	return line
}

// SensitiveLine reports whether line carries a secret.
func (d Dialect) SensitiveLine(line string) bool {
	return slices.ContainsFunc(d.Sensitive, func(re *regexp.Regexp) bool { return re == nil || re.MatchString(line) })
}

func (d Dialect) clone() Dialect {
	d.Comments = slices.Clone(d.Comments)
	d.Separators = slices.Clone(d.Separators)
	d.Terminators = slices.Clone(d.Terminators)
	d.Volatile = slices.Clone(d.Volatile)
	d.Sensitive = slices.Clone(d.Sensitive)
	d.SensitiveBlocks = slices.Clone(d.SensitiveBlocks)
	return d
}

func (d Dialect) comment(text string) bool {
	t := strings.TrimSpace(text)
	return slices.ContainsFunc(d.Comments, func(p string) bool { return strings.HasPrefix(t, p) })
}

func (d Dialect) separator(text string) bool {
	return slices.Contains(d.Separators, strings.TrimSpace(text))
}

func (d Dialect) terminator(text string) bool {
	return slices.Contains(d.Terminators, strings.TrimSpace(text))
}

func (d Dialect) volatile(text string) bool {
	return slices.ContainsFunc(d.Volatile, func(re *regexp.Regexp) bool { return re != nil && re.MatchString(text) })
}

func maskGroup(re *regexp.Regexp, line string) string {
	if re == nil {
		return secret.Mask
	}
	matches := re.FindAllStringSubmatchIndex(line, -1)
	if len(matches) == 0 {
		return line
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		if len(m) < 4 || m[2] < 0 || m[2] == m[3] {
			return secret.Mask
		}
		b.WriteString(line[last:m[2]])
		b.WriteString(secret.Mask)
		last = m[3]
	}
	b.WriteString(line[last:])
	return b.String()
}
