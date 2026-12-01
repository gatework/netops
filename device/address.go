package device

import (
	"fmt"
	"net/netip"
	"strings"

	"go4.org/netipx"
)

// ParseAddressRange parses a management address, CIDR, or inclusive first-last
// range. IPv4 ranges may use the final octet as the upper bound.
func ParseAddressRange(s string) (netipx.IPRange, error) {
	if strings.Contains(s, "/") {
		if p, err := netip.ParsePrefix(s); err == nil {
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			return netipx.RangeOfPrefix(p.Masked()), nil
		}
	} else {
		lo, hi, hasEnd := strings.Cut(s, "-")
		if start, err := netip.ParseAddr(lo); err == nil && start.Zone() == "" {
			start = start.Unmap()
			if !hasEnd {
				return netipx.IPRangeFrom(start, start), nil
			}
			if start.Is4() && !strings.ContainsAny(hi, ".:") {
				o := start.As4()
				hi = fmt.Sprintf("%d.%d.%d.%s", o[0], o[1], o[2], hi)
			}
			if end, err := netip.ParseAddr(hi); err == nil && end.Zone() == "" {
				if span := netipx.IPRangeFrom(start, end.Unmap()); span.IsValid() {
					return span, nil
				}
			}
		}
	}
	return netipx.IPRange{}, fmt.Errorf("无效的管理地址、网段或连续地址范围 %q", s)
}
