package config_test

import (
	"regexp"
	"slices"
	"testing"

	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/parse"
	"github.com/gatework/netops/v2/secret"
)

func TestBlockProjection(t *testing.T) {
	t.Parallel()
	d := config.Dialect{SensitiveBlocks: []config.SensitiveBlock{
		{Ancestor: regexp.MustCompile("^private$"), Child: regexp.MustCompile("^value")},
		{Ancestor: regexp.MustCompile("^opaque$")},
	}}
	const text = "! header\nprivate\n  nested\n   value MARKER\n     note MARKER\n  ordinary\nother\n  value visible\nopaque\n child MARKER\n"
	doc, err := config.Parse(t.Context(), text, d, parse.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	d.SensitiveBlocks[0] = config.SensitiveBlock{}
	doc.Dialect().SensitiveBlocks[1] = config.SensitiveBlock{}
	want := []string{"! header", "private", " nested", "  " + secret.Mask, "   " + secret.Mask, " ordinary", "other", " value visible", secret.Mask, " " + secret.Mask}
	if !slices.Equal(doc.Masked(), want) {
		t.Fatal("projection escaped its subtree or lost an unrelated sibling")
	}
	if !slices.Equal(doc.Dialect().MaskPath([]string{"private", "value MARKER", "note MARKER"}), []string{"private", secret.Mask, secret.Mask}) {
		t.Fatal("unsafe parent path")
	}
	if !slices.Equal(doc.Dialect().MaskBlock(nil, []string{"visible", "   missing parent", "tail"}), []string{"visible", secret.Mask, secret.Mask}) {
		t.Fatal("ambiguous subtree escaped")
	}
}
