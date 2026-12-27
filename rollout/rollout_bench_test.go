package rollout_test

import (
	"fmt"
	"net/netip"
	"testing"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/rollout"
)

func BenchmarkSchedule(b *testing.B) {
	for _, tc := range []struct {
		sites int
		key   func(device.Device) string
	}{
		{1, nil},
		{128, nil},
		{1, func(d device.Device) string { return d.ID }},
	} {
		b.Run(fmt.Sprintf("sites=%d/affinity=%t", tc.sites, tc.key != nil), func(b *testing.B) {
			ds := make([]device.Device, 512)
			for i := range ds {
				ds[i] = device.Device{ID: fmt.Sprint(i), Mgmt: netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}), Platform: "fake", Site: fmt.Sprint(i % tc.sites), Role: "access"}
			}
			s := rollout.Strategy{WaveSize: 8, Partition: func(d device.Device) string { return d.Site }, AntiAffinity: tc.key}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := rollout.Schedule(ds, s); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
