package config_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/parse"
	"github.com/gatework/netops/v2/secret"
)

func dialect() config.Dialect {
	return config.Dialect{Name: "test", Separators: []string{"#"}, Comments: []string{"!"}, Terminators: []string{"return"},
		Sensitive: []*regexp.Regexp{regexp.MustCompile(`(?:cipher|community) (\S+)`)}}
}

const sample = `#
 version 7.1.064, Release 5474
#
 sysname AC1
#
interface Vlan-interface10
 ip address 192.0.2.1 255.255.255.0
#
wlan service-template corp
 preshared-key pass-phrase cipher $c$3$abcdef==
 service-template enable
#
return
`

func TestParse_separators(t *testing.T) {
	t.Parallel()
	doc, err := config.Parse(t.Context(), sample, dialect(), parse.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	top := []string{}
	for n := range doc.Root().Children() {
		top = append(top, n.Text())
	}
	want := []string{"version 7.1.064, Release 5474", "sysname AC1", "interface Vlan-interface10", "wlan service-template corp"}
	if !slices.Equal(top, want) {
		t.Errorf("top = %q", top)
	}
	if n, ok := doc.Section("wlan service-template corp", "service-template enable"); !ok || n.Line().Number != 11 {
		t.Error("Section lookup")
	}
	masked := strings.Join(doc.Masked(), "\n")
	if strings.Contains(masked, "abcdef") || !strings.Contains(masked, "[REDACTED]") {
		t.Errorf("not masked:\n%s", masked)
	}
}

func TestDigest_ignoresVolatileLines(t *testing.T) {
	t.Parallel()
	a := "!Command: show running-config\n!Time: Mon Jan 1 2026\nhostname sw1\n!\ninterface Eth1/1\n  description up\n"
	b := "!Command: show running-config\n!Time: Tue Jan 2 2026\nhostname sw1\n!\ninterface Eth1/1\n description up\n"
	da, _ := config.Parse(t.Context(), a, dialect(), parse.Limits{})
	db, _ := config.Parse(t.Context(), b, dialect(), parse.Limits{})
	if da.Digest() != db.Digest() || da.RawDigest() == db.RawDigest() {
		t.Error("volatile lines or indentation width changed the digest")
	}
}

func TestRawDigestIncludesCapturePadding(t *testing.T) {
	t.Parallel()
	const raw = "host\x00name sw1\n"
	doc, err := config.Parse(t.Context(), raw, dialect(), parse.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if doc.RawDigest() != evidence.DigestString(raw) || !slices.Equal(doc.Normalized(), []string{"hostname sw1"}) {
		t.Fatal("raw identity or parsing changed")
	}
}

func FuzzParse(f *testing.F) {
	f.Add(sample)
	f.Add("hostname a\n interface x\n\t ip y\n!\n")
	f.Fuzz(func(t *testing.T, s string) {
		doc, err := config.Parse(t.Context(), s, dialect(), parse.Limits{})
		if errors.Is(err, parse.ErrLimit) && doc == nil {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for range doc.Root().Walk() {
			n++
		}
		if n != len(doc.Normalized()) {
			t.Fatal("normalized text and tree disagree")
		}
	})
}

func ExampleDialect_Mask() {
	fmt.Println(dialect().Mask("snmp-server community Pr1vate RO"))
	// Output: snmp-server community [REDACTED] RO
}

func TestMaskRejectsAmbiguousCapture(t *testing.T) {
	t.Parallel()
	const line = "token private"
	for _, re := range []*regexp.Regexp{
		nil,
		regexp.MustCompile("token"),
		regexp.MustCompile("token(?: value (.*))?"),
		regexp.MustCompile("token ()"),
	} {
		d := config.Dialect{Sensitive: []*regexp.Regexp{re}}
		if !d.SensitiveLine(line) || d.Mask(line) != secret.Mask {
			t.Fatal("incomplete sensitivity rule exposed a value")
		}
	}
}

func TestDocumentOwnsSensitivityRules(t *testing.T) {
	t.Parallel()
	d := dialect()
	d.Volatile = []*regexp.Regexp{nil}
	doc, err := config.Parse(t.Context(), "cipher private", d, parse.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	d.Sensitive[0] = regexp.MustCompile("unrelated")
	doc.Dialect().Sensitive[0] = regexp.MustCompile("different")
	if !slices.Equal(doc.Masked(), []string{"cipher " + secret.Mask}) {
		t.Fatal("caller changed the document's redaction rules")
	}
}

func TestDocumentLimitsBeforePadding(t *testing.T) {
	t.Parallel()
	const raw = "a\x00\x00\x00b"
	doc, err := config.Parse(t.Context(), raw, dialect(), parse.Limits{MaxBytes: 4})
	limit, ok := errors.AsType[*parse.LimitError](err)
	if doc != nil || !ok || limit.Resource != "bytes" || limit.Observed != len(raw) {
		t.Fatalf("raw limit bypassed: %v", err)
	}
	text := strings.Repeat("a", (32<<10)-1) + "\x00\x00b\n  c\n"
	doc, err = config.Parse(t.Context(), text, dialect(), parse.Limits{MaxBytes: len(text)})
	if err != nil || doc.Content().Text() != strings.ReplaceAll(text, "\x00", "") || doc.RawDigest() != evidence.DigestString(text) ||
		doc.Digest() != evidence.DigestString(strings.Join(doc.Normalized(), "\n")) {
		t.Fatalf("unexpected cleaned document: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d, err := config.Parse(ctx, "", dialect(), parse.Limits{}); d != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled empty document: %v", err)
	}
}

func TestDocumentOwnsTree(t *testing.T) {
	t.Parallel()
	doc, err := config.Parse(t.Context(), "parent\n child\nother\n", dialect(), parse.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	root := doc.Root()
	if root.Depth() != -1 || root.Parent() != nil || root.ChildCount() != 2 || root.ChildAt(-1) != nil || root.ChildAt(2) != nil {
		t.Fatal("bad root or out-of-range child")
	}
	child := root.ChildAt(0).ChildAt(0)
	if child.Parent().Text() != "parent" || child.Depth() != 1 || child.Indent() != 1 || child.Text() != "child" {
		t.Fatal("bad child metadata")
	}
	*child = parse.Node{}
	*root = parse.Node{}
	*doc.Content() = parse.Content{}
	for n := range doc.Root().Walk() {
		*n = parse.Node{}
	}
	for n := range doc.Root().Children() {
		*n = parse.Node{}
	}
	sections := doc.Sections("parent")
	*sections[0] = parse.Node{}
	sections[0] = nil
	n, ok := doc.Section("parent", "child")
	if !ok || n.Line().Number != 2 || doc.Content().Len() != 3 || doc.Root().LastLine() != 3 {
		t.Fatal("an exposed view mutated the document")
	}
}
