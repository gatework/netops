package ipset

import (
	"encoding"
	"fmt"
	"net/netip"
	"strings"

	"github.com/gatework/netops/v2/set/internal/interval"
)

// ErrLimit reports text over 8 MiB or a list of more than 65,536 items.
var ErrLimit = interval.ErrLimit

var (
	_ encoding.TextMarshaler   = Set{}
	_ encoding.TextUnmarshaler = (*Set)(nil)
)

// ParseRange reads exactly one address, CIDR or closed range. It rejects
// lists even if their items would coalesce to a single span.
func ParseRange(text string) (Range, error) {
	if len(text) > interval.MaxBytes {
		return Range{}, ErrLimit
	}
	r, ok := parseItem(strings.TrimSpace(text))
	if !ok {
		return Range{}, ErrInvalidAddress
	}
	return Range{from: r.Min, to: r.Max}, nil
}

// Parse reads a non-empty comma-separated list of addresses, CIDRs and
// inclusive ranges such as "192.0.2.1-192.0.2.7,2001:db8::/48". It ignores
// whitespace around items and the hyphen. Empty items, zones, descending
// ranges and mixed-family endpoints fail the entire list. See ErrLimit.
func Parse(text string) (Set, error) {
	n, err := interval.ItemCount(text)
	if err != nil {
		return Set{}, err
	}
	rs := make([]interval.Span[netip.Addr], 0, n)
	for item := range strings.SplitSeq(text, ",") {
		r, ok := parseItem(strings.TrimSpace(item))
		if !ok {
			return Set{}, fmt.Errorf("ipset: item %d: %w", len(rs)+1, ErrInvalidAddress)
		}
		rs = append(rs, r)
	}
	return Set{ranges: normalize(rs)}, nil
}

// String returns canonical comma-separated ranges. Empty sets produce "".
func (s Set) String() string {
	var buf strings.Builder
	for r := range s.All() {
		if buf.Len() > 0 {
			_ = buf.WriteByte(',')
		}
		_, _ = buf.WriteString(r.String())
	}
	return buf.String()
}

// MarshalText encodes the canonical list, or an empty string for the empty set.
func (s Set) MarshalText() ([]byte, error) {
	if s.Len() > interval.MaxItems {
		return nil, ErrLimit
	}
	return []byte(s.String()), nil
}

// UnmarshalText replaces the destination only on success. Unlike Parse, it
// accepts a zero-length encoding for the empty set. It requires exclusive
// access to the destination variable, without affecting earlier snapshots.
func (s *Set) UnmarshalText(text []byte) error {
	if len(text) > interval.MaxBytes {
		return ErrLimit
	}
	if len(text) == 0 {
		*s = Set{}
		return nil
	}
	parsed, err := Parse(string(text))
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

func parseItem(item string) (interval.Span[netip.Addr], bool) {
	var zero interval.Span[netip.Addr]
	if strings.Contains(item, "%") {
		return zero, false
	}
	if strings.Contains(item, "/") {
		p, err := netip.ParsePrefix(item)
		if err != nil {
			return zero, false
		}
		return prefixSpan(p), true
	}
	first, last, span := strings.Cut(item, "-")
	lo, err := netip.ParseAddr(strings.TrimSpace(first))
	if err != nil {
		return zero, false
	}
	hi := lo
	if span {
		hi, err = netip.ParseAddr(strings.TrimSpace(last))
		if err != nil || !validRange(lo, hi) {
			return zero, false
		}
	}
	return interval.Span[netip.Addr]{Min: lo, Max: hi}, true
}
