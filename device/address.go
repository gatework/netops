package device

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/gatework/netops/v2/set/ipset"
)

// ParseAddressRange parses a management address, CIDR, or inclusive first-last
// range. IPv4 ranges may use the final octet as the upper bound.
func ParseAddressRange(s string) (ipset.Range, error) {
	if strings.Contains(s, "/") {
		if p, err := netip.ParsePrefix(s); err == nil {
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			return ipset.RangeOfPrefix(p)
		}
	} else {
		lo, hi, hasEnd := strings.Cut(s, "-")
		if start, err := netip.ParseAddr(lo); err == nil && start.Zone() == "" {
			start = start.Unmap()
			if !hasEnd {
				return ipset.NewRange(start, start)
			}
			if start.Is4() && !strings.ContainsAny(hi, ".:") {
				o := start.As4()
				hi = fmt.Sprintf("%d.%d.%d.%s", o[0], o[1], o[2], hi)
			}
			if end, err := netip.ParseAddr(hi); err == nil && end.Zone() == "" {
				if span, err := ipset.NewRange(start, end.Unmap()); err == nil {
					return span, nil
				}
			}
		}
	}
	return ipset.Range{}, fmt.Errorf("无效的管理地址、网段或连续地址范围 %q", s)
}

// ParseAddressSet combines management address expressions into a set. It
// accepts the same syntax as ParseAddressRange, including IPv4 shorthand.
// Any invalid expression fails the whole list.
func ParseAddressSet(values []string) (ipset.Set, error) {
	var b ipset.Builder
	for _, value := range values {
		r, err := ParseAddressRange(value)
		if err != nil {
			return ipset.Set{}, err
		}
		b.AddRange(r.From(), r.To())
	}
	return b.Build()
}
