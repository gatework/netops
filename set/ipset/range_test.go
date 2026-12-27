package ipset_test

import (
	"errors"
	"net/netip"
	"testing"

	"github.com/gatework/netops/v2/set/ipset"
)

func TestNewRange(t *testing.T) {
	t.Parallel()
	first := netip.MustParseAddr("192.0.2.0")
	last := netip.MustParseAddr("192.0.2.255")
	inside := netip.MustParseAddr("192.0.2.70")
	mapped := netip.MustParseAddr("::ffff:192.0.2.70")
	zoneless := netip.MustParseAddr("fe80::1")
	span, err := ipset.NewRange(first, last)
	if err != nil || !span.IsValid() || !span.Contains(first) || !span.Contains(last) || !span.Contains(inside) || span.Contains(mapped) || span.Contains(first.Prev()) {
		t.Fatalf("address interval %s: %v", span, err)
	}
	block, err := ipset.RangeOfPrefix(netip.PrefixFrom(inside, 24))
	if err != nil || block != span {
		t.Fatalf("masked prefix %v: %v", block, err)
	}
	v6, err := ipset.RangeOfPrefix(netip.MustParsePrefix("::/0"))
	if err != nil || !v6.Contains(mapped) || v6.Contains(inside) || v6.Contains(zoneless.WithZone("en0")) || v6.Contains(netip.Addr{}) {
		t.Fatalf("IPv6 range %s: %v", v6, err)
	}
	for _, end := range []netip.Addr{{}, first, mapped, zoneless.WithZone("en0")} {
		r, err := ipset.NewRange(last, end)
		if !errors.Is(err, ipset.ErrInvalidAddress) || r.IsValid() || r.Contains(first) {
			t.Errorf("accepted %v-%v", last, end)
		}
	}
	if r, err := ipset.RangeOfPrefix(netip.Prefix{}); !errors.Is(err, ipset.ErrInvalidAddress) || r.IsValid() {
		t.Fatal("invalid prefix accepted")
	}
}
