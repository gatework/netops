package device_test

import (
	"net/netip"
	"testing"

	"github.com/gatework/netops/v2/device"
)

func TestParseAddressSet(t *testing.T) {
	t.Parallel()
	s, err := device.ParseAddressSet([]string{"192.0.2.1-3", "::ffff:192.0.2.4/126", "2001:db8::3/127"})
	if err != nil || s.String() != "192.0.2.1-192.0.2.7,2001:db8::2/127" {
		t.Fatalf("management addresses = %s, %v", s, err)
	}
	for _, bad := range []string{"", "192.0.2.5-2", "2001:db8::1-192.0.2.5", "fe80::1%en0", "::1,::2", "192.0.2.1-256", "any"} {
		got, err := device.ParseAddressSet([]string{"192.0.2.1", bad})
		if err == nil || !got.IsEmpty() {
			t.Fatalf("partial result for %q: %s %v", bad, got, err)
		}
	}
	if got, err := device.ParseAddressSet(nil); err != nil || !got.IsEmpty() {
		t.Fatalf("empty: %s %v", got, err)
	}
}

func TestParseAddressRange_Mapped(t *testing.T) {
	t.Parallel()
	r, err := device.ParseAddressRange("::ffff:192.0.2.7")
	if err != nil || !r.Contains(netip.MustParseAddr("192.0.2.7")) {
		t.Fatalf("mapped host = %v, %v", r, err)
	}
	r, err = device.ParseAddressRange("::ffff:192.0.2.7/95")
	if err != nil || r.Contains(netip.MustParseAddr("192.0.2.7")) || r.String() != "::fffe:0:0/95" {
		t.Fatalf("wide prefix = %v, %v", r, err)
	}
}
