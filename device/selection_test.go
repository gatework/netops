package device_test

import (
	"net/netip"
	"testing"

	"github.com/gatework/netops/v2/device"
)

func TestPositiveAndNegativeSelection(t *testing.T) {
	t.Parallel()
	d := device.Device{Name: "dc1-sw08", Mgmt: netip.MustParseAddr("192.0.2.8"), Vendor: "Cisco", Model: "N9K-C93180", Site: "dc1"}
	for _, tc := range []struct {
		name             string
		include, exclude []string
		want, possible   bool
	}{
		{"all", nil, nil, true, true},
		{"range and attributes", []string{"192.0.2.1-8 vendor=cisco model=N9K-*"}, nil, true, true},
		{"range misses", []string{"192.0.2.1-192.0.2.7"}, nil, false, false},
		{"union across flags", []string{"vendor=h3c", "ip=192.0.2.8"}, nil, true, true},
		{"union of addresses inside one clause", []string{"192.0.2.0/30,192.0.2.8-9,site=dc1"}, nil, true, true},
		{"exclude wins", []string{"192.0.2.0/24"}, []string{"ip=192.0.2.8-192.0.2.10"}, false, false},
		{"negative only with attributes", nil, []string{"vendor=cisco site=dc1"}, false, true},
		{"compound exclusion needs all fields", nil, []string{"192.0.2.8 vendor=h3c"}, true, true},
		{"exclude alias", []string{"dc1-*"}, []string{"hostname=old-leaf"}, false, true},
		{"include alias", []string{"hostname=old-leaf model=n9k-*"}, []string{"vendor=h3c"}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := device.ParseSelection(tc.include, tc.exclude)
			if err != nil || s.MatchNames(d, "OLD-LEAF") != tc.want || s.MayMatchAddress(d.Mgmt) != tc.possible {
				t.Fatalf("include %v, exclude %v: match %v, possible %v, err %v", tc.include, tc.exclude, s.MatchNames(d, "OLD-LEAF"), s.MayMatchAddress(d.Mgmt), err)
			}
		})
	}
	s, err := device.ParseSelection([]string{"2001:db8::1-2001:db8::ffff"}, []string{"2001:db8::8/125"})
	if err != nil || !s.MayMatchAddress(netip.MustParseAddr("2001:db8::7")) || s.MayMatchAddress(netip.MustParseAddr("2001:db8::f")) {
		t.Fatal("IPv6 range minus prefix", err)
	}
	s, err = device.ParseSelection([]string{"site=dc1 hostname=leaf"}, []string{"model=N7K-*"})
	if err != nil || s.MayMatchKnown(device.Device{Site: "dc2"}) || !s.MayMatchKnown(d) ||
		s.MayMatchKnown(device.Device{Model: "N7K-1"}) || !s.MayMatchKnown(device.Device{}) {
		t.Fatal("partial identity prefilter", err)
	}
	for _, invalid := range []string{"", "192.0.2.8-1", "192.0.2.8-299", "192.0.2.1-2001:db8::1", "192.0.2.7/33", "192.0.2.250-typo", "ip=oops", "model=["} {
		if _, err := device.ParseSelection(nil, []string{invalid}); err == nil {
			t.Errorf("invalid exclusion accepted: %q", invalid)
		}
	}
}
