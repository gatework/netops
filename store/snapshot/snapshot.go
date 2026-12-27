package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gatework/netops/v2/store/disk"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/store"
)

// Schema is the sidecar schema written by this package.
const Schema = 2

// MaxOutput bounds one stored output.
const MaxOutput = 64 << 20

const (
	maxSidecar = 1 << 20
	statusDir  = ".status"
	lockWait   = 10 * time.Second
	staleAge   = 10 * time.Minute
)

// ErrCorrupt reports a sidecar or output that fails verification.
var ErrCorrupt = errors.New("snapshot: corrupt capture")

// Store is a snapshot root. It is safe for concurrent use.
type Store struct {
	root *store.Store
	host netip.Addr
	key  string
}

// Open opens or creates a private snapshot root.
func Open(root string) (*Store, error) {
	st, err := store.Open(root)
	if err != nil {
		return nil, err
	}
	return &Store{root: st}, nil
}

// OpenExisting validates a private snapshot root without creating it.
func OpenExisting(root string) (*Store, error) {
	st, err := store.OpenExisting(root)
	if err != nil {
		return nil, err
	}
	return &Store{root: st}, nil
}

// OpenDevice opens the runtime cache for one inventory device in an environment.
func OpenDevice(environmentCache string, d device.Device) (*Store, error) {
	return openDevice(environmentCache, d, Open)
}

func openDevice(environmentCache string, d device.Device, open func(string) (*Store, error)) (*Store, error) {
	root, err := deviceRoot(environmentCache, d)
	if err != nil {
		return nil, err
	}
	s, err := open(root)
	if err != nil {
		return nil, err
	}
	s.host, s.key = d.Mgmt.Unmap(), filepath.Base(root)
	return s, nil
}

func deviceRoot(environmentCache string, d device.Device) (string, error) {
	d = d.Normalize()
	if err := d.Validate(); err != nil {
		return "", err
	}
	if environmentCache == "" || d.Platform == "" {
		return "", errors.New("snapshot: environment cache and platform required")
	}
	return filepath.Join(environmentCache, "runtime", store.DeviceKey(d, d.Labels["view"])), nil
}

// Root returns the absolute root directory.
func (s *Store) Root() string { return s.root.Root() }

// Hosts returns the stored device addresses in address order.
func (s *Store) Hosts() ([]netip.Addr, error) { return hosts(s.root.Root(), true) }

// List returns the device directories under root in address order. It
// only reads, so root need not be a private store (a corpus, an export).
func List(root string) ([]string, error) {
	hs, err := hosts(root, false)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(hs))
	for i, h := range hs {
		out[i] = filepath.Join(root, h.String())
	}
	return out, nil
}

// ReadAll reads an exported snapshot without creating a cache or lock files.
func ReadAll(ctx context.Context, root string) ([]capture.Capture, error) {
	return ReadSelected(ctx, root, nil)
}

// ReadSelected reads only the selected hosts from a fixed export; nil includes every host.
func ReadSelected(ctx context.Context, root string, keep func(netip.Addr) bool) ([]capture.Capture, error) {
	hs, err := hosts(root, false)
	if err != nil {
		return nil, err
	}
	captures := make([]capture.Capture, 0)
	for _, h := range hs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if keep != nil && !keep(h) {
			continue
		}
		c, err := ReadDir(ctx, filepath.Join(root, h.String()))
		if err != nil {
			return nil, err
		}
		captures = append(captures, c)
	}
	return captures, nil
}

func hosts(root string, includeBackup bool) ([]netip.Addr, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	var out []netip.Addr
	for _, e := range entries {
		name := e.Name()
		if includeBackup {
			name = strings.TrimSuffix(name, ".old")
		}
		if a, err := netip.ParseAddr(name); err == nil && e.IsDir() && a.String() == name && a.Zone() == "" {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	out = slices.Compact(out)
	// Import workers write by canonical device address. Reject aliases before
	// starting any worker so they cannot race to update the same live cache.
	for _, a := range out {
		if a.Is4In6() {
			if _, found := slices.BinarySearchFunc(out, a.Unmap(), netip.Addr.Compare); found {
				return nil, fmt.Errorf("%w: duplicate directories for %s", ErrCorrupt, a.Unmap())
			}
		}
	}
	return out, nil
}

// Load returns the capture of host; ok is false when none is stored.
func (s *Store) Load(ctx context.Context, host netip.Addr) (capture.Capture, bool, error) {
	return s.LoadCommands(ctx, host, nil)
}

// LoadCommands verifies only the requested command bodies. A nil list loads all commands.
func (s *Store) LoadCommands(ctx context.Context, host netip.Addr, commands []string) (capture.Capture, bool, error) {
	dir := s.dir(host)
	lock, err := s.lockCapture(ctx, host)
	if err != nil {
		return capture.Capture{}, false, err
	}
	defer lock.Close()
	var keep func(string) bool
	if commands != nil {
		keep = func(cmd string) bool { return slices.Contains(commands, cmd) }
	}
	return loadStored(ctx, dir, host, s.key, keep)
}

func loadStored(ctx context.Context, dir string, host netip.Addr, key string, keep func(string) bool) (capture.Capture, bool, error) {
	c, err := readCapture(ctx, dir, host.Unmap(), keep, readOptions{stored: true, key: key})
	if err != nil {
		var pathErr *fs.PathError
		if errors.Is(err, fs.ErrNotExist) && errors.As(err, &pathErr) && pathErr.Path == dir {
			backup := dir + ".old"
			c, err = readCapture(ctx, backup, host.Unmap(), keep, readOptions{stored: true, key: key})
			if errors.Is(err, fs.ErrNotExist) && errors.As(err, &pathErr) && pathErr.Path == backup {
				return capture.Capture{}, false, nil
			}
			return c, err == nil, err
		}
		return capture.Capture{}, false, err
	}
	return c, true, nil
}

// LoadAll returns every stored capture in address order.
func (s *Store) LoadAll(ctx context.Context) ([]capture.Capture, error) {
	hs, err := s.Hosts()
	if err != nil {
		return nil, err
	}
	out := make([]capture.Capture, 0, len(hs))
	for _, h := range hs {
		c, ok, err := s.Load(ctx, h)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// Save atomically replaces the stored capture of c.Host. Callers that merge
// should use Merge, which holds the device lock.
func (s *Store) Save(ctx context.Context, c capture.Capture) error {
	if err := s.bind(&c); err != nil {
		return err
	}
	lock, err := s.lockCapture(ctx, c.Host)
	if err != nil {
		return err
	}
	defer lock.Close()
	return WriteDir(ctx, s.dir(c.Host), c)
}

// Merge combines fresh with the stored capture of the same device under the
// device lock and saves the result, which it returns.
func (s *Store) Merge(ctx context.Context, fresh capture.Capture) (capture.Capture, error) {
	merged, _, err := s.merge(ctx, fresh, false, nil)
	return merged, err
}

// Lock acquires the writer lock of host.
func (s *Store) Lock(ctx context.Context, host netip.Addr) (io.Closer, error) {
	if err := s.checkHost(host); err != nil {
		return nil, err
	}
	return s.root.Lock(ctx, "snapshot/"+host.Unmap().String(), lockWait)
}

// LockRefresh serializes online refreshes independently of short snapshot writes.
func (s *Store) LockRefresh(ctx context.Context, host netip.Addr) (io.Closer, error) {
	if err := s.checkHost(host); err != nil {
		return nil, err
	}
	return s.root.Lock(ctx, "refresh/"+host.Unmap().String(), 10*time.Minute)
}

// Status returns the refresh status of host; ok is false when none is
// recorded or the record is unreadable (a damaged status only loses
// back-off, so it is not an error).
func (s *Store) Status(ctx context.Context, host netip.Addr) (st cache.Status, ok bool, err error) {
	if err := s.checkHost(host); err != nil {
		return cache.Status{}, false, err
	}
	st, ok, err = ReadStatus(ctx, s.root.Root(), host)
	if ok && s.key != "" && st.Receipt != nil && st.Receipt.DeviceKey() != s.key {
		return cache.Status{}, false, nil
	}
	return st, ok, err
}

// ReadStatus reads the receipt in an existing snapshot directory without creating it.
// Missing or invalid metadata is treated as absent, as it is in Store.Status.
func ReadStatus(ctx context.Context, root string, host netip.Addr) (cache.Status, bool, error) {
	if !host.IsValid() || host.Zone() != "" {
		return cache.Status{}, false, nil
	}
	body, _, err := disk.ReadFile(ctx, filepath.Join(root, statusDir, host.Unmap().String()+".json"), maxSidecar)
	if ctx.Err() != nil {
		return cache.Status{}, false, ctx.Err()
	}
	var out cache.Status
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err != nil || decoder.Decode(&out) != nil || decoder.Decode(new(any)) != io.EOF {
		return cache.Status{}, false, nil //nolint:nilerr // invalid history is treated as absent
	}
	if out.Receipt != nil && out.Receipt.Device.Mgmt.Unmap() != host.Unmap() {
		return cache.Status{}, false, nil
	}
	return out, true, nil
}

// SetStatus records the refresh status of host.
func (s *Store) SetStatus(ctx context.Context, host netip.Addr, st cache.Status) error {
	if err := s.checkHost(host); err != nil {
		return err
	}
	host = host.Unmap()
	if st.Receipt != nil && (st.Receipt.Device.Mgmt.Unmap() != host || s.key != "" && st.Receipt.DeviceKey() != s.key) {
		return errors.New("snapshot: mismatched status identity")
	}
	lock, err := s.root.Lock(ctx, "status/"+host.String(), lockWait)
	if err != nil {
		return err
	}
	defer lock.Close()
	prev, ok, err := s.Status(ctx, host)
	if err != nil {
		return err
	}
	if ok {
		// A slower, older attempt cannot replace a newer failure or success.
		sameDevice := st.Receipt == nil || prev.Receipt == nil || st.Receipt.DeviceKey() == prev.Receipt.DeviceKey()
		latestSuccess := st.LastSuccess
		if prev.LastSuccess.After(latestSuccess) {
			latestSuccess = prev.LastSuccess
		}
		if prev.LastAttempt.After(st.LastAttempt) {
			st = prev
		}
		if sameDevice {
			st.LastSuccess = latestSuccess
		}
	}
	_, err = s.root.WriteJSON(ctx, statusDir+"/"+host.String()+".json", st)
	return err
}

// StatusHosts includes devices that failed before producing any command output.
func (s *Store) StatusHosts() ([]netip.Addr, error) {
	return statusHosts(s.Root(), true)
}

// ListStatusHosts enumerates capture and status-only hosts in an existing
// snapshot directory without opening or creating a private store.
func ListStatusHosts(root string) ([]netip.Addr, error) {
	return statusHosts(root, false)
}

func statusHosts(root string, includeBackup bool) ([]netip.Addr, error) {
	hosts, err := hosts(root, includeBackup)
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(filepath.Join(root, statusDir))
	if errors.Is(err, fs.ErrNotExist) {
		return hosts, nil
	}
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.Type().IsRegular() {
			name, ok := strings.CutSuffix(f.Name(), ".json")
			a, err := netip.ParseAddr(name)
			if ok && err == nil {
				hosts = append(hosts, a)
			}
		}
	}
	slices.SortFunc(hosts, netip.Addr.Compare)
	return slices.Compact(hosts), nil
}

// ImportResult counts an import.
type ImportResult struct {
	Devices int          `json:"devices"`
	Updated int          `json:"updated"`
	Skipped []netip.Addr `json:"skipped,omitempty"`
}

func importCapture(ctx context.Context, dst string, fresh capture.Capture, preview bool) (bool, error) {
	if preview {
		old, found, err := loadStored(ctx, filepath.Join(dst, fresh.Host.String()), fresh.Host, fresh.DeviceKey, nil)
		if err != nil {
			return false, err
		}
		if !found {
			return true, nil
		}
		return importUpdate(old, fresh)
	}
	st, err := Open(dst)
	if err != nil {
		return false, err
	}
	st.host, st.key = fresh.Host, fresh.DeviceKey
	_, updated, err := st.merge(ctx, fresh, true, nil)
	return updated, err
}

// importUpdate requires an unambiguous observation before changing the live cache.
func importUpdate(old, fresh capture.Capture) (bool, error) {
	changed := false
	for _, o := range fresh.Outputs {
		prev, ok := old.Output(o.Command)
		if ok && prev.OK() && o.OK() && o.RecordedAt.Equal(prev.RecordedAt) && o.Raw != prev.Raw {
			return false, fmt.Errorf("%w: conflicting observations of %q at %s", ErrCorrupt, o.Command, o.RecordedAt)
		}
		if !ok || o.OK() && !prev.OK() || o.OK() == prev.OK() && o.RecordedAt.After(prev.RecordedAt) {
			changed = true
		}
	}
	return changed, nil
}

func (s *Store) checkHost(host netip.Addr) error {
	if !host.IsValid() || host.Zone() != "" || s.host.IsValid() && s.host != host.Unmap() {
		return errors.New("snapshot: invalid device address")
	}
	return nil
}

func (s *Store) bind(c *capture.Capture) error {
	if err := s.checkHost(c.Host); err != nil {
		return err
	}
	c.Host = c.Host.Unmap()
	if s.key != "" {
		if c.DeviceKey != "" && c.DeviceKey != s.key {
			return errors.New("snapshot: mismatched device identity")
		}
		c.DeviceKey = s.key
	}
	return nil
}

// lockCapture protects a generation during reads and replacement. It is
// separate from Lock, which callers may hold across several store operations.
func (s *Store) lockCapture(ctx context.Context, host netip.Addr) (io.Closer, error) {
	if err := s.checkHost(host); err != nil {
		return nil, err
	}
	return s.root.Lock(ctx, captureKey(host), lockWait)
}

func captureKey(host netip.Addr) string { return "capture/" + host.Unmap().String() }

// merge reports whether it wrote a capture. Import checks freshness under
// the same lock as the write so concurrent imports count each update once.
func (s *Store) merge(ctx context.Context, fresh capture.Capture, onlyNewer bool, report cache.MergeReport) (capture.Capture, bool, error) {
	if err := s.bind(&fresh); err != nil {
		return capture.Capture{}, false, err
	}
	lock, err := s.Lock(ctx, fresh.Host)
	if err != nil {
		return capture.Capture{}, false, err
	}
	defer lock.Close()
	// Save only needs the generation lock. Hold it across the full read and
	// replacement so a concurrent Save cannot be overwritten by a stale merge.
	generation, err := s.lockCapture(ctx, fresh.Host)
	if err != nil {
		return capture.Capture{}, false, err
	}
	defer generation.Close()
	dir := s.dir(fresh.Host)
	old, ok, err := loadStored(ctx, dir, fresh.Host, s.key, nil)
	if err != nil {
		return capture.Capture{}, false, err
	}
	if ok {
		if onlyNewer {
			changed, err := importUpdate(old, fresh)
			if err != nil || !changed {
				return old, false, err
			}
		}
		merged := old.Merge(fresh)
		if report != nil {
			classify(report, old, fresh, merged)
		}
		fresh = merged
	}
	if err := WriteDir(ctx, dir, fresh); err != nil {
		return capture.Capture{}, false, err
	}
	return fresh, true, nil
}

func (s *Store) dir(host netip.Addr) string {
	return filepath.Join(s.root.Root(), host.Unmap().String())
}

// WriteDir atomically replaces dir with the capture.
func WriteDir(ctx context.Context, dir string, c capture.Capture) error {
	return writeDir(ctx, dir, c, exportScope{})
}

type exportScope struct {
	environment string
	view        string
}

// WriteExport writes one device in a transferable runtime set. The enclosing
// environment, inventory key, logical view and complete command count are
// required on import. WriteDir remains the private, local representation.
func WriteExport(ctx context.Context, dir, environment string, d device.Device, c capture.Capture) error {
	d = d.Normalize()
	if d.Validate() != nil || d.Platform == "" || c.Host.Unmap() != d.Mgmt || c.Empty() || strings.TrimSpace(environment) == "" ||
		strings.TrimSpace(environment) != environment || filepath.Base(dir) != d.Mgmt.String() {
		return ErrCorrupt
	}
	scope := exportScope{environment: environment, view: d.Labels["view"]}
	key := store.DeviceKey(d, scope.view)
	if c.DeviceKey != "" && c.DeviceKey != key {
		return ErrCorrupt
	}
	c.DeviceKey = key
	return writeDir(ctx, dir, c, scope)
}

func writeDir(ctx context.Context, dir string, c capture.Capture, scope exportScope) error {
	if !c.Host.IsValid() || c.Host.Zone() != "" {
		return errors.New("snapshot: invalid capture address")
	}
	if host, err := netip.ParseAddr(filepath.Base(dir)); err == nil && host.Unmap() != c.Host.Unmap() {
		return errors.New("snapshot: mismatched directory address")
	}
	return writeGeneration(ctx, dir, func(staging string) error {
		for i, o := range c.Outputs {
			base := filepath.Join(staging, outputName(i+1, o.Command))
			if err := writeOutput(ctx, base, c, o, scope); err != nil {
				return err
			}
		}
		return nil
	})
}

// writeGeneration publishes the prepared directory and keeps the previous
// generation readable if preparing any of its command pairs fails.
func writeGeneration(ctx context.Context, dir string, prepare func(string) error) (err error) {
	if err := disk.PrepareDir(filepath.Dir(dir)); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(dir), "."+filepath.Base(dir)+".")
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(staging)
		}
	}()
	if err := prepare(staging); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := disk.SyncDir(staging); err != nil {
		return fmt.Errorf("snapshot: sync: %w", err)
	}
	return replaceDir(staging, dir)
}

// replaceDir swaps staging into dir, keeping the old directory as
// "<dir>.old" until the swap succeeds.
func replaceDir(staging, dir string) error {
	old := ""
	if _, err := os.Stat(dir); err == nil {
		old = dir + ".old"
		if err := os.RemoveAll(old); err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
		if err := os.Rename(dir, old); err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
	}
	if err := os.Rename(staging, dir); err != nil {
		if old != "" {
			_ = os.Rename(old, dir)
		}
		return fmt.Errorf("snapshot: %w", err)
	}
	if err := disk.SyncDir(filepath.Dir(dir)); err != nil {
		return fmt.Errorf("snapshot: sync: %w", err)
	}
	if old != "" {
		_ = os.RemoveAll(old)
	}
	return nil
}
