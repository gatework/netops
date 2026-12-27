package store

import (
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
)

// DeviceKey partitions stored observations by inventory identity and logical view.
func DeviceKey(d device.Device, view string) string {
	return cache.DeviceKey(d, view)
}
