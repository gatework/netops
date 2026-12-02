package store

import (
	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/device"
)

// DeviceKey partitions stored observations by inventory identity and logical view.
func DeviceKey(d device.Device, view string) string {
	return cache.DeviceKey(d, view)
}
