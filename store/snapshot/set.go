// Package snapshot stores verified device observations.
package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/internal/layout"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/backup"
	"github.com/gatework/netops/v2/store/disk"
)

// Member binds a device identity and view to its imported evidence.
type Member struct {
	// A configuration import cannot establish a live identity. Preserve
	// adverse evidence so that replay cannot silently upgrade it.
	Source     cache.Source            `json:"source,omitempty"`
	Identity   evidence.IdentityStatus `json:"identity,omitempty"`
	Device     device.Device           `json:"device"`
	Reason     string                  `json:"reason,omitempty"`
	Status     string                  `json:"status"`
	Digest     evidence.Digest         `json:"digest,omitempty"`
	ObservedAt time.Time               `json:"observed_at,omitzero"`
	TimeBasis  string                  `json:"time_basis,omitempty"`
}

// Manifest identifies one immutable import. Its canonical JSON digest is its ID.
type Manifest struct {
	Schema      int          `json:"schema"`
	Environment string       `json:"environment"`
	Kind        string       `json:"kind"`
	Members     []Member     `json:"members"`
	Skipped     []netip.Addr `json:"skipped,omitempty"`
}

// Set is a published evidence set in a named environment.
type Set struct {
	Manifest Manifest
	ID       string
	root     string
	byHost   map[netip.Addr]Member
}

// StoragePaths isolates immutable imports from replaceable runtime data.
type StoragePaths = layout.StoragePaths

// RuntimeDir returns the canonical command capture directory.
func (s *Set) RuntimeDir() string { return filepath.Join(s.root, "runtime") }

// ConfigDir returns the canonical configuration backup directory.
func (s *Set) ConfigDir() string { return filepath.Join(s.root, "configurations") }

// OpenSet verifies the manifest digest before returning its replay paths.
func OpenSet(ctx context.Context, cacheDir, id string) (*Set, error) {
	return OpenSetAt(ctx, layout.LegacyStorage(cacheDir).Snapshots, id)
}

// OpenSetAt verifies a snapshot in an explicitly selected immutable store.
func OpenSetAt(ctx context.Context, snapshotsDir, id string) (*Set, error) {
	root, body, err := readManifest(ctx, snapshotsDir, id)
	if err != nil {
		return nil, err
	}
	return decodeSet(root, id, body)
}

func readManifest(ctx context.Context, snapshotsDir, id string) (string, []byte, error) {
	if snapshotsDir == "" || !evidence.Digest(id).Valid() {
		return "", nil, fmt.Errorf("snapshot: invalid snapshot ID %q", id)
	}
	root := filepath.Join(snapshotsDir, id)
	st, err := store.OpenExisting(root)
	if err != nil {
		return "", nil, err
	}
	b, err := st.Read(ctx, "manifest.json", 64<<20)
	if err != nil {
		return "", nil, err
	}
	if string(evidence.DigestOf(b)) != id {
		return "", nil, ErrCorrupt
	}
	return root, b, ctx.Err()
}

func decodeSet(root, id string, b []byte) (*Set, error) {
	s := &Set{ID: id, root: root}
	if err := json.Unmarshal(b, &s.Manifest); err != nil || s.Manifest.Schema != Schema {
		return nil, ErrCorrupt
	}
	if err := s.indexMembers(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Set) indexMembers() error {
	if s.Manifest.Kind != "runtime" && s.Manifest.Kind != "configuration" {
		return ErrCorrupt
	}
	s.byHost = make(map[netip.Addr]Member, len(s.Manifest.Members))
	for _, m := range s.Manifest.Members {
		host := m.Device.Mgmt.Unmap()
		if m.Source != "" && !m.Source.Available() {
			return ErrCorrupt
		}
		if m.Identity != "" && (m.Identity != evidence.IdentityMismatch && m.Identity != evidence.IdentityUnavailable || m.Identity == evidence.IdentityMismatch && m.Status == "available") {
			return ErrCorrupt
		}
		if _, exists := s.byHost[host]; exists || m.Device.Validate() != nil {
			return ErrCorrupt
		}
		m.Device = m.Device.Clone()
		s.byHost[host] = m
	}
	return nil
}

// SetIDs lists published sets in deterministic order.
func SetIDs(cacheDir string) ([]string, error) {
	return SetIDsAt(layout.LegacyStorage(cacheDir).Snapshots)
}

// SetIDsAt lists immutable snapshots without consulting the live cache.
func SetIDsAt(snapshotsDir string) ([]string, error) {
	if snapshotsDir == "" {
		return nil, errors.New("snapshot: missing snapshot directory")
	}
	entries, err := os.ReadDir(snapshotsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, e := range entries {
		if e.IsDir() && evidence.Digest(e.Name()).Valid() {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

type importer struct {
	paths     StoragePaths
	inventory *device.Inventory
	staging   *store.Store
	set       Set
	result    ImportResult
	seen      map[netip.Addr]bool
	failures  []error
}

func (i *importer) target(host netip.Addr) (device.Device, bool) {
	d, ok := i.inventory.ByAddr(host)
	if ok {
		i.seen[d.Mgmt] = true
		i.result.Devices++
	} else {
		i.result.Skipped = append(i.result.Skipped, host)
	}
	return d, ok
}

// missing records selected inventory devices for which the input contained no evidence.
func (i *importer) missing() []device.Device {
	var out []device.Device
	for _, d := range i.inventory.All() {
		if !i.seen[d.Mgmt] {
			i.add(Member{Device: d, Status: string(backup.StatusMissing), Reason: "not_in_source"})
			out = append(out, d)
		}
	}
	return out
}

func (i *importer) runtime(ctx context.Context, dirs []string) error {
	i.set.Manifest.Kind = "runtime"
	type result struct {
		m        Member
		updated  bool
		cacheErr error
	}
	rows := make([]result, len(dirs))
	g, work := errgroup.WithContext(ctx)
	// Each worker holds a whole device capture and two directory generations.
	g.SetLimit(4)
	for n, path := range dirs {
		if work.Err() != nil {
			break
		}
		host, err := netip.ParseAddr(filepath.Base(path))
		if err != nil {
			return err
		}
		d, ok := i.target(host)
		if !ok {
			continue
		}
		g.Go(func() error {
			m, updated, cacheErr, err := i.runtimeMember(work, path, d)
			rows[n] = result{m, updated, cacheErr}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, row := range rows {
		if row.m.Device.Mgmt.IsValid() {
			i.add(row.m)
			if row.cacheErr != nil {
				i.failures = append(i.failures, fmt.Errorf("%s: %w", row.m.Device.ID, row.cacheErr))
			}
			if row.updated {
				i.result.Updated++
			}
		}
	}
	i.missing()
	// Never promote any member when another selected export failed validation.
	// Expected missing/partial members can still be documented in a fixed set.
	for _, row := range rows {
		if row.m.Status == "invalid" || row.cacheErr != nil {
			i.result.Updated = 0
			return errors.Join(ErrCorrupt, errors.Join(i.failures...))
		}
	}
	if len(i.failures) > 0 {
		i.result.Updated = 0
	}
	return nil
}

// ReadExport validates a complete transferable runtime member against the
// expected inventory device, view and environment without importing it. Never
// use an external file to assert that a live session matched inventory.
func ReadExport(ctx context.Context, dir, environment string, d device.Device) (capture.Capture, error) {
	if err := ctx.Err(); err != nil {
		return capture.Capture{}, err
	}
	d = d.Normalize()
	if d.Validate() != nil || d.Platform == "" || environment == "" || environment != strings.TrimSpace(environment) || filepath.Base(dir) != d.Mgmt.String() {
		return capture.Capture{}, ErrCorrupt
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return capture.Capture{}, fmt.Errorf("snapshot: %w", err)
	}
	if !info.IsDir() {
		return capture.Capture{}, ErrCorrupt
	}
	scope := exportScope{environment: environment, view: d.Labels["view"]}
	key := store.DeviceKey(d, scope.view)
	c, err := readCapture(ctx, dir, d.Mgmt, nil, readOptions{stored: true, key: key, export: scope})
	if err != nil {
		return capture.Capture{}, err
	}
	if c.Empty() {
		return capture.Capture{}, ErrCorrupt
	}
	// A file from outside this process cannot attest a live session. Preserve
	// adverse evidence, but do not upgrade a file claim to a trusted match.
	for n := range c.Outputs {
		if c.Outputs[n].Identity == evidence.IdentityMatched {
			c.Outputs[n].Identity = evidence.IdentityUnavailable
		}
	}
	return c, nil
}

func (i *importer) runtimeMember(ctx context.Context, path string, d device.Device) (Member, bool, error, error) {
	m := Member{Device: d, Status: "available"}
	c, err := ReadExport(ctx, path, i.set.Manifest.Environment, d)
	if err != nil {
		m.Status, m.Reason = "invalid", "invalid_capture"
		return m, false, nil, ctx.Err()
	}
	m.Digest, m.ObservedAt = captureDigest(c), c.RecordedAt()
	if len(c.Failures()) != 0 {
		m.Status = "partial"
	}
	if i.staging != nil {
		if err := WriteDir(ctx, filepath.Join(i.set.RuntimeDir(), d.Mgmt.String()), c); err != nil {
			return m, false, nil, err
		}
	}
	dst, err := deviceRoot(i.paths.Cache, d)
	if err != nil {
		return m, false, nil, err
	}
	updated, err := importCapture(ctx, dst, c, true)
	return m, updated, err, ctx.Err()
}

// VerifyCapture checks a full device replay against its immutable import receipt.
func (m Member) VerifyCapture(c capture.Capture) error {
	if c.Host != m.Device.Mgmt || c.DeviceKey != store.DeviceKey(m.Device, m.Device.Labels["view"]) || !m.Digest.Valid() || m.Digest != captureDigest(c) {
		return fmt.Errorf("snapshot: %s: %w", m.Device.ID, ErrCorrupt)
	}
	return nil
}

func captureDigest(c capture.Capture) evidence.Digest {
	h := captureHash(c.Host, c.Prompt)
	for _, o := range c.Outputs {
		hashCommand(h, o, o.Digest())
	}
	return h.Sum()
}

func captureHash(host netip.Addr, prompt string) *evidence.Hasher {
	return evidence.NewHasher("netops/runtime-set/v1").String("host", host.String()).String("prompt", prompt)
}

func hashCommand(h *evidence.Hasher, o capture.Output, digest evidence.Digest) {
	h.String("command", o.Command).String("body", string(digest)).String("failure", string(o.Failure)).
		String("at", o.RecordedAt.UTC().Format(time.RFC3339Nano)).Int("duration_ms", o.Duration.Milliseconds())
	if o.CollectionID != "" || o.Identity != "" {
		h.String("collection", o.CollectionID).String("identity", string(o.Identity))
	}
	if o.RecordedPrompts != nil {
		h.String("before", o.RecordedPrompts.Before).String("after", o.RecordedPrompts.After)
	}
}
func (i *importer) add(m Member) {
	i.set.Manifest.Members = append(i.set.Manifest.Members, m)
	if m.Status != "available" {
		i.failures = append(i.failures, fmt.Errorf("%s: %s", m.Device.ID, m.Status))
	}
}

func (i *importer) configurations(ctx context.Context, src string) error {
	dir, err := backup.Open(ctx, src)
	if err != nil {
		return err
	}
	if dir.Counts().Selected == 0 {
		return errors.New("snapshot: no device evidence found")
	}
	i.set.Manifest.Kind = "configuration"
	var st *store.Store
	if i.staging != nil {
		st, err = store.Open(i.set.ConfigDir())
		if err != nil {
			return err
		}
	}
	selected, receipts, err := i.importConfigurations(ctx, st, dir)
	if err != nil {
		return err
	}
	for _, d := range i.missing() {
		selected = append(selected, d)
		receipts = append(receipts, backup.FileReceipt{Selection: backup.Target(d), Status: string(backup.StatusMissing), Code: "not_in_source"})
	}
	if st != nil {
		if err := backup.Begin(ctx, st, selected); err != nil {
			return err
		}
		return backup.Finish(ctx, st, receipts)
	}
	return nil
}

type configurationResult struct {
	member     Member
	receipt    backup.FileReceipt
	updated    bool
	archiveErr error
}

// Each worker owns one receipt. Selection, archive errors and the manifest
// stay in directory order even when different devices finish out of order.
func (i *importer) importConfigurations(ctx context.Context, st *store.Store, dir *backup.Directory) ([]device.Device, []backup.FileReceipt, error) {
	records := dir.Records()
	rows := make([]configurationResult, len(records))
	selected := make([]device.Device, 0, len(records))
	g, work := errgroup.WithContext(ctx)
	// Overlap durable writes for small backups. Bound source bytes separately
	// so large inputs do not multiply the peak by the worker count. The same
	// limit is enforced on read even if a file grows after enumeration.
	g.SetLimit(16)
	budget := semaphore.NewWeighted(archive.MaxConfig)
	for _, r := range records {
		if work.Err() != nil {
			break
		}
		d, ok := i.target(r.Host)
		if !ok {
			continue
		}
		n := len(selected)
		selected = append(selected, d)
		g.Go(func() error {
			cost := importLimit(r.Bytes)
			if err := budget.Acquire(work, cost); err != nil {
				return err
			}
			defer budget.Release(cost)
			return rows[n].importConfig(work, i.paths.Configurations, st, dir, r, d)
		})
	}
	err := g.Wait()
	receipts := make([]backup.FileReceipt, 0, len(selected))
	for n, d := range selected {
		row := &rows[n]
		if row.updated {
			i.result.Updated++
		}
		if err != nil {
			continue // retain only the count of committed archive writes
		}
		if row.archiveErr != nil {
			i.failures = append(i.failures, fmt.Errorf("%s: %w", d.ID, row.archiveErr))
		}
		i.add(row.member)
		receipts = append(receipts, row.receipt)
	}
	if err != nil {
		return nil, nil, err
	}
	return selected, receipts, ctx.Err()
}

func importLimit(size int64) int64 {
	// A small floor allows ordinary files to vary between stat and read.
	// Collector-backed files still require exact size and digest matches.
	return min(archive.MaxConfig, max(64<<10, size))
}

func (res *configurationResult) importConfig(ctx context.Context, root string, st *store.Store, dir *backup.Directory, r backup.Record, d device.Device) error {
	m, row := &res.member, &res.receipt
	*m = Member{Device: d, Status: string(r.Status), Reason: r.Reason, TimeBasis: r.TimeBasis}
	*row = backup.FileReceipt{Selection: backup.Target(d), Status: string(r.Status), Code: r.Reason}
	if r.SessionIdentity == evidence.IdentityMismatch || r.SessionIdentity == evidence.IdentityUnavailable {
		m.Identity, row.SessionIdentity = r.SessionIdentity, r.SessionIdentity
	}
	if !r.Matches(d) {
		m.Status = "identity_conflict"
		row.Status = string(backup.StatusConflict)
		m.Reason = m.Status
		row.Code = m.Reason
		return nil
	}
	if r.Status != backup.StatusAvailable {
		return nil
	}
	if r.Source != "" && !r.Source.Available() {
		m.Status, m.Reason = "invalid", "invalid_receipt"
		row.Status, row.Code = m.Status, m.Reason
		return nil
	}
	m.Source = r.Source
	body, at, ok, err := dir.Read(ctx, r.Host, importLimit(r.Bytes))
	if err != nil || !ok || body == "" || !utf8.ValidString(body) {
		m.Status = "invalid"
		m.Reason = "file_unreadable"
		if errors.Is(err, backup.ErrIntegrity) {
			m.Reason = "integrity_mismatch"
		}
		row.Status = m.Status
		row.Code = m.Reason
		return ctx.Err()
	}
	m.Digest = evidence.DigestString(body)
	m.ObservedAt = at.UTC()
	if st != nil {
		*row, err = backup.Save(ctx, st, d, []byte(body), at, r.Source)
		row.TimeBasis, row.SessionIdentity = r.TimeBasis, m.Identity
		if err != nil {
			return err
		}
	}
	if m.Identity == evidence.IdentityUnavailable || m.Source == cache.SourceReused || m.Source == cache.SourceFallback {
		return nil
	}
	entry := config.Backup{Device: store.DeviceKey(d, d.Labels["view"]), Text: body, At: at, Source: "backup"}
	res.updated, res.archiveErr = archive.Import(ctx, root, entry, st == nil)
	return ctx.Err()
}

// ImportSet canonicalizes external evidence once and merges observations into
// the live cache by timestamp. A preview computes the same ID without writes.
func ImportSet(ctx context.Context, cacheDir, environment string, inventory *device.Inventory, src string, preview bool) (ImportResult, *Set, error) {
	return ImportSetAt(ctx, layout.LegacyStorage(cacheDir), environment, inventory, src, preview)
}

// ImportSetAt publishes a fixed set and updates the appropriate live evidence
// using independent, explicitly resolved storage roots.
func ImportSetAt(ctx context.Context, paths StoragePaths, environment string, inventory *device.Inventory, src string, preview bool) (ImportResult, *Set, error) {
	i := importer{paths: paths, inventory: inventory, seen: make(map[netip.Addr]bool)}
	i.set.Manifest = Manifest{Schema: Schema, Environment: environment, Members: []Member{}}
	if paths.Cache == "" || paths.Configurations == "" || paths.Snapshots == "" || inventory == nil {
		return i.result, nil, errors.New("snapshot: environment and inventory required")
	}
	dirs, err := List(src)
	if err != nil {
		return i.result, nil, err
	}
	root := paths.Snapshots
	if !preview {
		parent, err := store.Open(root)
		if err != nil {
			return i.result, nil, err
		}
		tmp, err := os.MkdirTemp(parent.Root(), ".import-")
		if err != nil {
			return i.result, nil, err
		}
		defer os.RemoveAll(tmp)
		i.set.root = tmp
		i.staging, err = store.Open(tmp)
		if err != nil {
			return i.result, nil, err
		}
		if len(dirs) > 0 {
			if _, err := store.Open(i.set.RuntimeDir()); err != nil {
				return i.result, nil, err
			}
		}
	}
	if len(dirs) > 0 {
		if strings.TrimSpace(environment) == "" || strings.TrimSpace(environment) != environment {
			return i.result, nil, ErrCorrupt
		}
		err = i.runtime(ctx, dirs)
	} else {
		err = i.configurations(ctx, src)
	}
	if err != nil {
		return i.result, nil, err
	}
	if err = ctx.Err(); err != nil {
		return i.result, nil, err
	}
	return i.finish(ctx, root, preview)
}

func (i *importer) finish(ctx context.Context, root string, preview bool) (ImportResult, *Set, error) {
	i.set.Manifest.Skipped = i.result.Skipped
	if err := i.set.indexMembers(); err != nil {
		return i.result, nil, err
	}
	body, err := json.Marshal(i.set.Manifest)
	if err != nil {
		return i.result, nil, err
	}
	i.set.ID = string(evidence.DigestOf(body))
	if !preview {
		if err := i.publish(ctx, root, body); err != nil {
			if i.set.Manifest.Kind == "runtime" {
				i.result.Updated = 0
			}
			return i.result, nil, err
		}
		if i.set.Manifest.Kind == "runtime" && len(i.failures) == 0 {
			if err := i.installRuntime(ctx); err != nil {
				return i.result, &i.set, err
			}
		}
	}
	return i.result, &i.set, errors.Join(i.failures...)
}

// Install only verified, frozen members, never a second read of an external
// directory. Recheck update winners under the per-device generation lock.
func (i *importer) installRuntime(ctx context.Context) error {
	i.result.Updated = 0
	for _, m := range i.set.Manifest.Members {
		dst, err := deviceRoot(i.paths.Cache, m.Device)
		if err != nil {
			return err
		}
		c, err := i.set.ReadCommands(ctx, m.Device.Mgmt, nil)
		if err != nil {
			return err
		}
		updated, err := importCapture(ctx, dst, c, false)
		if err != nil {
			return err
		}
		if updated {
			i.result.Updated++
		}
	}
	return nil
}

func (i *importer) publish(ctx context.Context, dir string, manifest []byte) error {
	if _, err := i.staging.Write(ctx, "manifest.json", manifest); err != nil {
		return err
	}
	dest := filepath.Join(dir, i.set.ID)
	if err := os.Rename(i.set.root, dest); err != nil {
		// A concurrent or earlier import may already own this immutable ID.
		// Confirm its bodies still match before reporting a successful repeat.
		old, openErr := OpenSetAt(ctx, dir, i.set.ID)
		if openErr != nil {
			return errors.Join(err, openErr)
		}
		for _, m := range old.Manifest.Members {
			if m.Status == "available" || m.Status == "partial" {
				if err := old.VerifyMember(ctx, m.Device.Mgmt); err != nil {
					return err
				}
			}
		}
	}
	if err := disk.SyncDir(dir); err != nil {
		return err
	}
	i.set.root = dest
	return nil
}

// OpenBoundSet refuses replay after the inventory reassigns a management
// address to a different device or configuration view.
func OpenBoundSet(ctx context.Context, cacheDir, environment, id string, members *device.Inventory) (*Set, error) {
	return OpenBoundSetAt(ctx, layout.LegacyStorage(cacheDir).Snapshots, environment, id, members)
}

// OpenBoundSetAt requires both the selected environment and inventory identities
// to match the immutable evidence in snapshotsDir.
func OpenBoundSetAt(ctx context.Context, snapshotsDir, environment, id string, members *device.Inventory) (*Set, error) {
	s, err := OpenSetAt(ctx, snapshotsDir, id)
	if err != nil {
		return nil, err
	}
	if err := s.bind(ctx, environment, members); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Set) bind(ctx context.Context, environment string, members *device.Inventory) error {
	if s.Manifest.Environment != environment || members == nil {
		return errors.New("snapshot: environment identity mismatch")
	}
	for _, m := range s.Manifest.Members {
		old := m.Device
		d, ok := members.ByAddr(old.Mgmt)
		if !ok || d.ID != old.ID || d.Platform != old.Platform || d.Labels["view"] != old.Labels["view"] {
			return fmt.Errorf("snapshot: device identity changed for %s", old.ID)
		}
	}
	return ctx.Err()
}
