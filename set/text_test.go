package set_test

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/set"
)

func TestDifferenceAndText(t *testing.T) {
	t.Parallel()
	a := set.New(set.Range[int]{Min: 1, Max: 10}, set.Range[int]{Min: 20, Max: 30})
	b := set.New(set.Range[int]{Min: 3, Max: 4}, set.Range[int]{Min: 10, Max: 22}, set.Range[int]{Min: 30, Max: 40})
	if got := a.Difference(b).Compact(); got != "1-2,5-9,23-29" {
		t.Fatalf("Difference = %q", got)
	}
	if n, ok := a.Size(); !ok || n != 21 {
		t.Fatalf("Size = %d, %v", n, ok)
	}
	full := set.New(set.Range[uint64]{Min: 0, Max: math.MaxUint64})
	if _, ok := full.Size(); ok {
		t.Fatal("full uint64 domain must overflow Size")
	}
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"", "", true},
		{" 1-4, 7 ,3", "1-4,7", true},
		{"-5--3,-1", "-5--3,-1", true},
		{"4-1", "", false},
		{"1-128", "", false},
		{"1,,2", "", false},
		{"x", "", false},
		{"200", "", false},
	} {
		s, err := set.Parse[int8](tc.in)
		if (err == nil) != tc.ok {
			t.Fatalf("Parse(%q) err = %v", tc.in, err)
		}
		if err != nil {
			if !errors.Is(err, set.ErrSyntax) {
				t.Fatalf("Parse(%q) err = %v, want ErrSyntax", tc.in, err)
			}
			continue
		}
		text, _ := s.MarshalText()
		if string(text) != tc.want {
			t.Fatalf("Parse(%q) = %q, want %q", tc.in, text, tc.want)
		}
		var back set.Set[int8]
		if err := back.UnmarshalText(text); err != nil || !back.Equal(s) {
			t.Fatalf("round trip %q: %v", text, err)
		}
	}
	if _, err := set.Parse[uint8]("-1"); !errors.Is(err, set.ErrSyntax) {
		t.Fatalf("negative unsigned: %v", err)
	}
}

func TestTextLimits(t *testing.T) {
	t.Parallel()
	limit := strings.Repeat("1,", 65535) + "1"
	s, err := set.Parse[int](limit)
	if err != nil || s.Compact() != "1" {
		t.Fatalf("at limit: %v, %v", s, err)
	}
	var b set.Builder[int]
	for i := range 65537 {
		b.Add(i*2, i*2)
	}
	if _, err := b.Build().MarshalText(); !errors.Is(err, set.ErrLimit) {
		t.Fatalf("oversize marshal: %v", err)
	}
	for _, text := range []string{limit + ",1", strings.Repeat(" ", 8<<20) + "1"} {
		if _, err := set.Parse[int](text); !errors.Is(err, set.ErrLimit) {
			t.Fatalf("oversize parse: %v", err)
		}
		if err := s.UnmarshalText([]byte(text)); !errors.Is(err, set.ErrLimit) || s.Compact() != "1" {
			t.Fatalf("oversize decode: %v, %v", s, err)
		}
	}
}

func TestSet_TextEncoding(t *testing.T) {
	t.Parallel()
	s, err := set.Parse[uint16]("100,101,4094")
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []any{s, &s} {
		got, err := json.Marshal(in)
		if err != nil || string(got) != `"100-101,4094"` {
			t.Fatalf("marshal = %s, %v", got, err)
		}
	}
	copyOfS, iter := s, s.All()
	if err := json.Unmarshal([]byte(`"3,65536"`), &s); !errors.Is(err, set.ErrSyntax) || !s.Equal(copyOfS) {
		t.Fatalf("invalid update: %v, %v", s, err)
	}
	if err := json.Unmarshal([]byte(`""`), &s); err != nil || !s.IsEmpty() {
		t.Fatalf("empty update: %v, %v", s, err)
	}
	if copyOfS.Compact() != "100-101,4094" || !slices.Equal(slices.Collect(iter), copyOfS.Ranges()) {
		t.Fatal("snapshot changed after decode")
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"", "0", "-5--3,-2", "1-0", "2,,4", "+1", "-9223372036854775808-9223372036854775807", "18446744073709551615", "18446744073709551616", "9,\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 4096 {
			return
		}
		checkParse[int64](t, text)
		checkParse[uint64](t, text)
		checkParse[int8](t, text)
		checkParse[port](t, text)
	})
}

func checkParse[T set.Integer](t *testing.T, text string) {
	t.Helper()
	old := set.New(set.Range[T]{Min: 8, Max: 17})
	s := old
	value, err := set.Parse[T](text)
	err2 := s.UnmarshalText([]byte(text))
	if err != nil {
		if !errors.Is(err, set.ErrSyntax) || !errors.Is(err2, set.ErrSyntax) || !s.Equal(old) || !value.IsEmpty() {
			t.Fatal("invalid parse changed destination or lost error")
		}
		return
	}
	if err2 != nil || !s.Equal(value) {
		t.Fatal("unmarshal differs from parse")
	}
	requireTextRoundTrip(t, value)
}

func TestParse_InvalidLowerBound(t *testing.T) {
	t.Parallel()
	if _, err := set.Parse[uint8]("999-1000"); !errors.Is(err, set.ErrSyntax) {
		t.Fatal(err)
	}
}
