package ipset

import (
	"encoding/binary"
	"math/bits"
	"net/netip"

	"github.com/gatework/netops/v2/set/internal/interval"
)

// Range is a closed interval of addresses of one family. The zero value is
// invalid. Use NewRange, RangeOfPrefix, Set.All or Set.Ranges.
type Range struct {
	from, to netip.Addr
}

// NewRange returns a closed interval of valid unzoned addresses. Endpoints
// must be in ascending order and belong to the same address family.
func NewRange(from, to netip.Addr) (Range, error) {
	if !validRange(from, to) {
		return Range{}, ErrInvalidAddress
	}
	return Range{from: from, to: to}, nil
}

// RangeOfPrefix masks the host bits and returns all addresses of p.
func RangeOfPrefix(p netip.Prefix) (Range, error) {
	if !p.IsValid() {
		return Range{}, ErrInvalidAddress
	}
	r := prefixSpan(p)
	return Range{from: r.Min, to: r.Max}, nil
}

// IsValid reports whether r is a constructed range. The zero value is invalid.
func (r Range) IsValid() bool { return r.from.IsValid() }

// Contains reports whether the valid, unzoned address a belongs to r.
func (r Range) Contains(a netip.Addr) bool {
	return r.IsValid() && valid(a) && !a.Less(r.from) && !r.to.Less(a)
}

// From returns the first included address.
func (r Range) From() netip.Addr { return r.from }

// To returns the last included address.
func (r Range) To() netip.Addr { return r.to }

// Prefix returns the exact prefix for r if it is one aligned block.
func (r Range) Prefix() (netip.Prefix, bool) {
	if !r.IsValid() {
		return netip.Prefix{}, false
	}
	a, b := r.from.As16(), r.to.As16()
	n := bits.LeadingZeros64(binary.BigEndian.Uint64(a[:8]) ^ binary.BigEndian.Uint64(b[:8]))
	if n == 64 {
		n += bits.LeadingZeros64(binary.BigEndian.Uint64(a[8:]) ^ binary.BigEndian.Uint64(b[8:]))
	}
	host := 128 - n
	if host > alignment(r.from) || lastAddr(r.from, host) != r.to {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(r.from, r.from.BitLen()-host), true
}

// String formats a singleton as an address, an aligned block as a CIDR,
// and all other valid ranges as two addresses separated by a hyphen.
func (r Range) String() string {
	if r.from == r.to {
		return r.from.String()
	}
	if p, ok := r.Prefix(); ok {
		return p.String()
	}
	return r.from.String() + "-" + r.to.String()
}

// appendPrefixes greedily takes the largest aligned block that fits.
// Any exact cover must cover the first remaining address with a block no
// larger than this one. The cursor advances past that block on every step.
func (r Range) appendPrefixes(out []netip.Prefix) []netip.Prefix {
	for lo := r.from; ; {
		host := alignment(lo)
		hi := lastAddr(lo, host)
		for r.to.Less(hi) {
			host--
			hi = lastAddr(lo, host)
		}
		out = append(out, netip.PrefixFrom(lo, lo.BitLen()-host))
		if hi == r.to {
			return out
		}
		lo = hi.Next()
	}
}

// width calculates to-from across the low 64-bit carry boundary.
func (r Range) width() (uint64, bool) {
	a, b := r.from.As16(), r.to.As16()
	lo, borrow := bits.Sub64(binary.BigEndian.Uint64(b[8:]), binary.BigEndian.Uint64(a[8:]), 0)
	hi, _ := bits.Sub64(binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(a[:8]), borrow)
	return lo, hi == 0
}

type addressOrder struct{}

func (addressOrder) Compare(a, b netip.Addr) int  { return a.Compare(b) }
func (addressOrder) Next(a netip.Addr) netip.Addr { return a.Next() }
func (addressOrder) Prev(a netip.Addr) netip.Addr { return a.Prev() }

func valid(a netip.Addr) bool { return a.IsValid() && a.Zone() == "" }

func validRange(lo, hi netip.Addr) bool {
	return valid(lo) && valid(hi) && lo.BitLen() == hi.BitLen() && !hi.Less(lo)
}

func prefixSpan(p netip.Prefix) interval.Span[netip.Addr] {
	first := p.Masked().Addr()
	return interval.Span[netip.Addr]{Min: first, Max: lastAddr(first, first.BitLen()-p.Bits())}
}

// alignment counts trailing zero bits without crossing a family boundary.
func alignment(a netip.Addr) int {
	buf := a.As16()
	n := bits.TrailingZeros64(binary.BigEndian.Uint64(buf[8:]))
	if n == 64 {
		n += bits.TrailingZeros64(binary.BigEndian.Uint64(buf[:8]))
	}
	return min(n, a.BitLen())
}

// lastAddr sets the host bits of an aligned address. Preserve the original
// family even when the resulting bytes are in the IPv4-mapped IPv6 space.
func lastAddr(first netip.Addr, host int) netip.Addr {
	buf := first.As16()
	for i := len(buf) - 1; host > 0; i-- {
		buf[i] |= 0xff >> (8 - min(host, 8))
		host -= 8
	}
	if first.Is4() {
		return netip.AddrFrom4([4]byte(buf[12:]))
	}
	return netip.AddrFrom16(buf)
}
