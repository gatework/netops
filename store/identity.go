package store

import (
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
)

// DeviceKey partitions stored observations by inventory identity and logical view.
func DeviceKey(d device.Device, view string) string {
	d = d.Normalize()
	return string(evidence.DigestString(d.ID + "\x00" + d.Mgmt.String() + "\x00" + d.Platform + "\x00" + view))
}
