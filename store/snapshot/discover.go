package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
)

// Discover recovers a standalone inventory from private runtime receipts.
// It never infers a device from an address-only directory or a command
// body. Two identities sharing a management address or ID require the
// caller to supply an explicit inventory instead of guessing a view.
func Discover(ctx context.Context, root string) (*device.Inventory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if root == "" {
		return nil, errors.New("snapshot: missing discovery root")
	}
	dir, err := OpenExisting(filepath.Join(root, "runtime"))
	if errors.Is(err, fs.ErrNotExist) {
		return &device.Inventory{}, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir.Root())
	if err != nil {
		return nil, fmt.Errorf("snapshot: list runtime: %w", err)
	}
	var devices []device.Device
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() || !evidence.Digest(entry.Name()).Valid() {
			continue
		}
		d, ok, err := discoverDevice(ctx, dir.Root(), entry.Name())
		if err != nil {
			return nil, err
		}
		if ok {
			devices = append(devices, d)
		}
	}
	inv, report := device.New(devices)
	if len(report.Rejected) != 0 {
		return nil, fmt.Errorf("%w: ambiguous runtime identities, supply an inventory", ErrCorrupt)
	}
	return inv, ctx.Err()
}

func discoverDevice(ctx context.Context, root, key string) (device.Device, bool, error) {
	st, err := OpenExisting(filepath.Join(root, key))
	if err != nil {
		return device.Device{}, false, err
	}
	hosts, err := st.StatusHosts()
	if err != nil {
		return device.Device{}, false, err
	}
	if len(hosts) == 0 {
		return device.Device{}, false, nil
	}
	if len(hosts) != 1 {
		return device.Device{}, false, ErrCorrupt
	}
	status, ok, err := st.Status(ctx, hosts[0])
	if err != nil || !ok || status.Receipt == nil {
		return device.Device{}, false, err
	}
	d := status.Receipt.Device.Normalize()
	if d.Platform == "" || status.Receipt.DeviceKey() != key || d.Validate() != nil {
		return device.Device{}, false, ErrCorrupt
	}
	return d, true, nil
}

// ReadPrompt returns an alias source for a particular inventory device and
// view. Verify the first command body and its sidecar under the same lock
// as normal reads. Missing evidence supplies no alias.
func ReadPrompt(ctx context.Context, root string, d device.Device) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	st, err := openDevice(root, d, OpenExisting)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	lock, err := st.lockCapture(ctx, st.host)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	first := true
	c, _, err := loadStored(ctx, st.dir(st.host), st.host, st.key, func(string) bool {
		keep := first
		first = false
		return keep
	})
	if err != nil {
		return "", err
	}
	return c.Prompt, nil
}
