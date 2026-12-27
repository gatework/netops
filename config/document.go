package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/parse"
)

// Document is a parsed configuration. It is immutable and safe for
// concurrent use.
type Document struct {
	dialect    Dialect
	content    *parse.Content
	root       *parse.Node
	normalized []string
	digest     evidence.Digest
	raw        evidence.Digest
}

// Parse indexes text under limits and builds the tree, normalized text and
// digest of a configuration in dialect d.
func Parse(ctx context.Context, text string, d Dialect, limits parse.Limits) (*Document, error) {
	// Index before stripping capture padding. Both limits and the raw
	// digest must apply to the exact input supplied by the caller.
	content, err := parse.New(ctx, text, limits)
	if err != nil {
		return nil, err
	}
	doc := &Document{dialect: d.clone(), content: content, raw: content.Digest()}
	clean, err := stripPadding(ctx, text)
	if err != nil {
		return nil, err
	}
	if len(clean) != len(text) {
		doc.content, err = parse.New(ctx, clean, limits)
		if err != nil {
			return nil, err
		}
	}
	doc.root, err = parse.Tree(ctx, doc.content.All(), parse.TreeOptions{
		Reset: func(l parse.Line) bool { return doc.dialect.separator(l.Text) },
		Skip:  doc.skip,
	})
	if err != nil {
		return nil, err
	}
	if err := doc.normalize(ctx); err != nil {
		return nil, err
	}
	return doc, nil
}

const chunkSize = 32 << 10

func stripPadding(ctx context.Context, text string) (string, error) {
	var out strings.Builder
	start := 0
	for i := 0; i < len(text); i += chunkSize {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk := text[i:min(i+chunkSize, len(text))]
		if !strings.Contains(chunk, "\x00") {
			continue
		}
		out.WriteString(text[start:i])
		out.WriteString(strings.ReplaceAll(chunk, "\x00", ""))
		start = i + len(chunk)
	}
	if start == 0 {
		return text, nil
	}
	out.WriteString(text[start:])
	return out.String(), nil
}

// Dialect returns the dialect the document was parsed with.
func (doc *Document) Dialect() Dialect { return doc.dialect.clone() }

// Content returns an indexed view of the input after removing NUL padding.
func (doc *Document) Content() *parse.Content {
	c := *doc.content
	return &c
}

// Root returns the root of the configuration tree. Top-level commands are
// its children.
func (doc *Document) Root() *parse.Node {
	root := *doc.root
	return &root
}

// Section follows a path of exact command texts from the top level.
func (doc *Document) Section(path ...string) (*parse.Node, bool) { return doc.Root().Find(path...) }

// Sections returns the top-level commands starting with keyword, such as
// every "interface".
func (doc *Document) Sections(keyword string) []*parse.Node {
	return doc.root.ChildrenWithPrefix(keyword)
}

// Normalized returns the configuration without comments, separators,
// terminators, blank and volatile lines, re-indented one space per level.
// Two saves of an unchanged configuration normalize identically.
func (doc *Document) Normalized() []string { return append([]string(nil), doc.normalized...) }

// Masked returns Normalized with every secret masked, for display and
// reports.
func (doc *Document) Masked() []string {
	return doc.dialect.MaskBlock(nil, doc.normalized)
}

// Digest returns the digest of the normalized text. It identifies the
// configuration content independently of timestamps and formatting.
func (doc *Document) Digest() evidence.Digest { return doc.digest }

// RawDigest returns the digest of the original text.
func (doc *Document) RawDigest() evidence.Digest { return doc.raw }

// normalize hashes lines incrementally, avoiding a second full copy of
// the configuration and checking cancellation even within a long line.
func (doc *Document) normalize(ctx context.Context) error {
	h := sha256.New()
	for n := range doc.root.Walk() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(doc.normalized) != 0 {
			_, _ = h.Write([]byte{'\n'})
		}
		line := strings.Repeat(" ", n.Depth()) + n.Text()
		doc.normalized = append(doc.normalized, line)
		for i := 0; i < len(line); i += chunkSize {
			if err := ctx.Err(); err != nil {
				return err
			}
			_, _ = io.WriteString(h, line[i:min(i+chunkSize, len(line))])
		}
	}
	doc.digest = evidence.Digest(hex.EncodeToString(h.Sum(nil)))
	return ctx.Err()
}

func (doc *Document) skip(l parse.Line) bool {
	t := strings.TrimSpace(l.Text)
	return t == "" || doc.dialect.comment(l.Text) || doc.dialect.terminator(l.Text) || doc.dialect.volatile(l.Text)
}
