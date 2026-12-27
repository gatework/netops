package config

import (
	"regexp"
	"strings"

	"github.com/gatework/netops/v2/secret"
)

// SensitiveBlock hides a matching child and all its descendants below an
// ancestor. Expressions see command text without indentation. A nil ancestor
// applies everywhere. A nil child protects the entire matching block.
type SensitiveBlock struct {
	Ancestor *regexp.Regexp
	Child    *regexp.Regexp
}

func (b SensitiveBlock) covers(path []string, line string) bool {
	active := b.Ancestor == nil
	for _, part := range path {
		if active && (b.Child == nil || b.Child.MatchString(part)) {
			return true
		}
		if !active && b.Ancestor.MatchString(part) {
			active = true
		}
	}
	if b.Child == nil {
		return active || b.Ancestor.MatchString(line)
	}
	return active && b.Child.MatchString(line)
}

// MaskAt projects one command using its original, unmasked ancestor path.
// Only normalized indentation is retained for protected subtrees.
func (d Dialect) MaskAt(path []string, line string) string {
	text := strings.TrimLeft(line, " \t")
	for _, rule := range d.SensitiveBlocks {
		if rule.covers(path, text) {
			return line[:len(line)-len(text)] + secret.Mask
		}
	}
	return d.Mask(line)
}

// MaskPath returns a display copy of a path, evaluating each command
// against the original ancestors even when an ancestor is itself masked.
func (d Dialect) MaskPath(path []string) []string {
	out := make([]string, len(path))
	for i, line := range path {
		out[i] = d.MaskAt(path[:i], line)
	}
	return out
}

// MaskBlock projects a normalized subtree with one space per depth level.
// path names its original enclosing commands. A malformed jump in depth
// suppresses the remaining block because its parentage is ambiguous.
func (d Dialect) MaskBlock(path, lines []string) []string {
	out := make([]string, len(lines))
	parents := append([]string(nil), path...)
	for i, line := range lines {
		text := strings.TrimLeft(line, " ")
		depth := len(path) + len(line) - len(text)
		if depth > len(parents) {
			for j := i; j < len(lines); j++ {
				out[j] = secret.Mask
			}
			break
		}
		parents = parents[:depth]
		out[i] = d.MaskAt(parents, line)
		parents = append(parents, text)
	}
	return out
}
