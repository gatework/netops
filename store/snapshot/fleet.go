package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"time"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/device"
)

// Fleet routes runtime evidence by inventory identity within an environment.
type Fleet struct {
	root    string
	members *device.Inventory
}

// NewFleet limits runtime reads and writes to the given inventory.
func NewFleet(root string, members *device.Inventory) *Fleet {
	return &Fleet{root: root, members: members}
}

// ValidateDevice checks the request against the inventory identity and view
// used to select its runtime store. It performs no I/O.
func (f *Fleet) ValidateDevice(d device.Device) error {
	d = d.Normalize()
	member, ok := f.members.ByAddr(d.Mgmt)
	if !ok || member.ID != d.ID || member.Platform != d.Platform || member.Labels["view"] != d.Labels["view"] {
		return fmt.Errorf("snapshot: %s outside selected inventory or view", d.Mgmt)
	}
	return nil
}

// LockRefresh coordinates online readers of the same inventory identity.
func (f *Fleet) LockRefresh(ctx context.Context, host netip.Addr) (io.Closer, error) {
	st, err := f.deviceStore(host, true)
	if err != nil {
		return nil, err
	}
	return st.LockRefresh(ctx, host)
}

// Load reads the available capture for a selected device.
func (f *Fleet) Load(ctx context.Context, host netip.Addr) (capture.Capture, bool, error) {
	return f.LoadCommands(ctx, host, nil)
}

// LoadCommands reads selected command bodies in the device's environment and view.
func (f *Fleet) LoadCommands(ctx context.Context, host netip.Addr, commands []string) (capture.Capture, bool, error) {
	if err := ctx.Err(); err != nil {
		return capture.Capture{}, false, err
	}
	st, err := f.deviceStore(host, false)
	if errors.Is(err, os.ErrNotExist) {
		return capture.Capture{}, false, nil
	}
	if err != nil {
		return capture.Capture{}, false, err
	}
	return st.LoadCommands(ctx, host, commands)
}

// Merge persists observations in the selected device store.
func (f *Fleet) Merge(ctx context.Context, c capture.Capture) (capture.Capture, error) {
	st, err := f.deviceStore(c.Host, true)
	if err != nil {
		return capture.Capture{}, err
	}
	return st.Merge(ctx, c)
}

// MergeCommands updates only the observed commands in the selected device store.
func (f *Fleet) MergeCommands(ctx context.Context, fresh capture.Capture) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	st, err := f.deviceStore(fresh.Host, true)
	if err != nil {
		return err
	}
	return st.MergeCommands(ctx, fresh)
}

// Status reads the most recent refresh status for a device.
func (f *Fleet) Status(ctx context.Context, host netip.Addr) (cache.Status, bool, error) {
	if err := ctx.Err(); err != nil {
		return cache.Status{}, false, err
	}
	st, err := f.deviceStore(host, false)
	if errors.Is(err, os.ErrNotExist) {
		return cache.Status{}, false, nil
	}
	if err != nil {
		return cache.Status{}, false, err
	}
	return st.Status(ctx, host)
}

// SetStatus records the refresh status for a selected device.
func (f *Fleet) SetStatus(ctx context.Context, host netip.Addr, status cache.Status) error {
	st, err := f.deviceStore(host, true)
	if err != nil {
		return err
	}
	return st.SetStatus(ctx, host, status)
}

// LoadAll returns available captures from the selected inventory.
func (f *Fleet) LoadAll(ctx context.Context) ([]capture.Capture, error) {
	var out []capture.Capture
	for _, d := range f.members.All() {
		c, ok, err := f.Load(ctx, d.Mgmt)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// Import resolves legacy snapshot addresses against the selected inventory.
// Preview only reads existing files. Unselected addresses are reported as skipped.
func (f *Fleet) Import(ctx context.Context, src string, preview bool) (ImportResult, error) {
	return importSnapshots(ctx, src, preview, func(host netip.Addr) (string, bool, error) {
		d, ok := f.members.ByAddr(host)
		if !ok {
			return "", false, nil
		}
		root, err := deviceRoot(f.root, d)
		return root, true, err
	})
}

// Prune removes interrupted writes in existing selected device stores.
func (f *Fleet) Prune(now time.Time) (int, error) {
	total := 0
	for _, d := range f.members.All() {
		st, err := f.deviceStore(d.Mgmt, false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return total, err
		}
		n, err := st.Prune(now)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (f *Fleet) deviceStore(host netip.Addr, create bool) (*Store, error) {
	d, ok := f.members.ByAddr(host)
	if !ok {
		return nil, fmt.Errorf("snapshot: %s outside selected inventory", host)
	}
	root, err := deviceRoot(f.root, d)
	if err != nil {
		return nil, err
	}
	if !create {
		if _, err := os.Stat(root); err != nil {
			return nil, err
		}
	}
	return Open(root)
}
