package ipset_test

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/set/ipset"
)

func TestParseRange(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"192.0.2.1", " ::/0 ", "::ffff:192.0.2.1/120", "192.0.2.1-192.0.2.7"} {
		r, err := ipset.ParseRange(text)
		if err != nil || !r.IsValid() || r.String() != mustParse(t, text).String() {
			t.Errorf("single range %q = %v %v", text, r, err)
		}
	}
	for _, text := range []string{"", "any", "192.0.2.1,192.0.2.2", "fe80::1%en0", "::1-192.0.2.2"} {
		if r, err := ipset.ParseRange(text); !errors.Is(err, ipset.ErrInvalidAddress) || r.IsValid() {
			t.Errorf("accepted %q", text)
		}
	}
	if _, err := ipset.ParseRange(strings.Repeat(" ", 8<<20) + "1"); !errors.Is(err, ipset.ErrLimit) {
		t.Fatal(err)
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ text, want string }{
		{" 2001:db8::1,192.0.2.129/25 ,192.0.2.1/25 ", "192.0.2.0/24,2001:db8::1"},
		{"::ffff:192.0.2.1/120,192.0.2.1", "192.0.2.1,::ffff:192.0.2.0/120"},
		{"::ffff:ffff:ffff:ffff - 0:0:0:1::", "::ffff:ffff:ffff:ffff-0:0:0:1::"},
		{"192.0.2.0-192.0.2.7,192.0.2.2", "192.0.2.0/29"},
		{"192.0.2.1-192.0.2.7", "192.0.2.1-192.0.2.7"},
		{"192.0.2.1/32,::/128", "192.0.2.1,::"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			s := mustParse(t, tc.text)
			if s.String() != tc.want {
				t.Fatalf("got %s, want %s", s, tc.want)
			}
			body, err := json.Marshal(s)
			if err != nil || string(body) != `"`+tc.want+`"` {
				t.Fatalf("JSON: %s %v", body, err)
			}
			var back ipset.Set
			if err := json.Unmarshal(body, &back); err != nil || !s.Equal(back) {
				t.Fatalf("round trip: %s %v", back, err)
			}
		})
	}
}

func TestParse_Invalid(t *testing.T) {
	t.Parallel()
	old := mustParse(t, "192.0.2.0/24")
	for _, text := range []string{"", " ", "any", "none", "192.0.2.1,", "::1,,::2", "::1, ,::2", "192.0.2.1-10", "192.0.2.2-192.0.2.1", "::2-::1", "::/129", "192.0.2.1/33", "192.0.2.1-::1", "fe80::1%en0", "fe80::1%en-0/64", "fe80::1-fe80::2%en0", "bad", "192.0.2.0/24,invalid"} {
		s, err := ipset.Parse(text)
		if !errors.Is(err, ipset.ErrInvalidAddress) || !s.IsEmpty() {
			t.Errorf("Parse(%q) = %s %v", text, s, err)
		}
		if text != "" {
			dest := old
			if err := dest.UnmarshalText([]byte(text)); !errors.Is(err, ipset.ErrInvalidAddress) || !dest.Equal(old) {
				t.Fatalf("invalid decode %q: %v %v", text, dest, err)
			}
		}
	}
	s := old
	if err := s.UnmarshalText(nil); err != nil || !s.IsEmpty() {
		t.Fatal("empty encoding")
	}
	for _, text := range []string{strings.Repeat("::1,", 65536) + "::1", strings.Repeat(" ", 8<<20) + "1"} {
		if _, err := ipset.Parse(text); !errors.Is(err, ipset.ErrLimit) {
			t.Fatalf("limit: %v", err)
		}
		if err := s.UnmarshalText([]byte(text)); !errors.Is(err, ipset.ErrLimit) || !s.IsEmpty() {
			t.Fatalf("limit: %v", err)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, text := range []string{"", "::", "fe80::1%en0", "::/0,0.0.0.0/0", "192.0.2.7/28", "::ffff:192.0.2.1", "::1-::3", "192.0.2.1,invalid"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 4096 {
			return
		}
		start := mustParse(t, "192.0.2.100")
		dest := start
		s, err := ipset.Parse(text)
		decErr := dest.UnmarshalText([]byte(text))
		if text == "" {
			if err == nil || decErr != nil || !dest.IsEmpty() {
				t.Fatal("empty wire encoding and input list confused")
			}
			return
		}
		if err != nil {
			if !s.IsEmpty() || !errors.Is(err, ipset.ErrInvalidAddress) || decErr == nil || !dest.Equal(start) {
				t.Fatal("partial result after failure")
			}
			return
		}
		if decErr != nil || !s.Equal(dest) || !mustParse(t, s.String()).Equal(s) {
			t.Fatal("text mismatch")
		}
		ps := s.Prefixes()
		rebuilt, err := ipset.New(ps...)
		if err != nil || !s.Equal(rebuilt) {
			t.Fatal("CIDR mismatch")
		}
		for _, p := range ps {
			if p != p.Masked() || !s.ContainsPrefix(p) || p.Bits() > 0 && s.ContainsPrefix(netip.PrefixFrom(p.Addr(), p.Bits()-1)) {
				t.Fatalf("non-minimal prefix %v", p)
			}
		}
	})
}

func TestSet_LargeEncoding(t *testing.T) {
	t.Parallel()
	var b ipset.Builder
	for i := range 65537 {
		b.AddAddr(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}))
	}
	merged, err := b.Build()
	if err != nil || merged.Len() != 1 {
		t.Fatalf("typed input coalescing: %v, %v", merged, err)
	}
	if _, ok := (ipset.Range{}).Prefix(); ok {
		t.Fatal("zero range has a prefix")
	}
	b.Reset()
	for i := range 65537 {
		b.AddAddr(netip.AddrFrom4([4]byte{10, byte(i >> 15), byte(i >> 7), byte(i << 1)}))
	}
	s, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarshalText(); !errors.Is(err, ipset.ErrLimit) {
		t.Fatalf("marshal limit: %v", err)
	}
}
