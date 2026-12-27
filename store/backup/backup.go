// Package backup indexes offline device configuration files without modifying them.
package backup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
)

// Entry identifies a configuration in its source directory.
type Entry struct {
	Host     netip.Addr `json:"host"`
	Name     string     `json:"name"`
	Vendor   string     `json:"vendor,omitempty"`
	File     string     `json:"file"`
	identity *device.Device
}

// Device returns the recorded device identity, including the original model,
// site and labels when the collector supplied them.
func (e Entry) Device() device.Device {
	if e.identity != nil {
		return e.identity.Clone()
	}
	return device.Device{Mgmt: e.Host, Name: e.Name, Vendor: e.Vendor}.Normalize()
}

// Status describes the source evidence available for one selected target.
type Status string

// Source statuses. An available file with a collector digest is verified by Read.
const (
	StatusAvailable Status = "available"
	StatusMissing   Status = "missing"
	StatusInvalid   Status = "invalid"
	StatusConflict  Status = "conflict"
)

// Record describes one selected row, including selections with no usable file.
type Record struct {
	Entry
	SessionIdentity cache.IdentityStatus `json:"identity,omitempty"`
	CollectionID    string               `json:"collection_id,omitempty"`
	// identityVerified binds the planned identity to the successful receipt.
	identityVerified bool

	Status Status `json:"status"`
	// Reason is a stable code. Collector diagnostic text is never exposed.
	Reason string `json:"reason,omitempty"`
	// CapturedAt is the collector's completion time, or the file modification
	// time for a legacy directory. Digest is the collector's SHA-256 when
	// provided. Bytes is the expected length for available records.
	CapturedAt time.Time    `json:"observed_at,omitzero"`
	TimeBasis  string       `json:"time_basis,omitempty"`
	Source     cache.Source `json:"source,omitempty"`
	Format     string       `json:"format,omitempty"`
	Digest     string       `json:"sha256,omitempty"`
	Bytes      int64        `json:"bytes"`
}

// Counts distinguishes selected devices from usable configuration files.
type Counts struct {
	Selected  int `json:"selected"`
	Available int `json:"available"`
	Missing   int `json:"missing"`
	Invalid   int `json:"invalid"`
	Conflicts int `json:"conflicts"`
}

// Add counts one selected row in its source status bucket.
func (c *Counts) Add(status Status) {
	c.Selected++
	switch status {
	case StatusAvailable:
		c.Available++
	case StatusMissing:
		c.Missing++
	case StatusConflict:
		c.Conflicts++
	case StatusInvalid:
		c.Invalid++
	default:
		c.Invalid++
	}
}

// ErrIntegrity reports that the bytes read differ from a collector receipt.
var ErrIntegrity = errors.New("backup: configuration differs from receipt")

// Directory is an immutable inventory. Only Read opens configuration bodies.
type Directory struct {
	root    string
	records []Record
	byHost  map[netip.Addr]int
	counts  Counts
}

// Root is the resolved directory used for this index and all its reads.
func (d *Directory) Root() string { return d.root }

// Counts reports the outcome of indexing the source.
func (d *Directory) Counts() Counts { return d.counts }

// Records returns a copy of every selection in plan order, or in filename
// order for directories without a plan. Conflicts retain all affected rows.
func (d *Directory) Records() []Record { return slices.Clone(d.records) }

// Entries returns the configurations that can be read by host address.
func (d *Directory) Entries() []Entry {
	if d.counts.Available == 0 {
		return nil
	}
	out := make([]Entry, 0, d.counts.Available)
	for _, r := range d.records {
		if r.Status == StatusAvailable {
			out = append(out, r.Entry)
		}
	}
	return out
}

// Open uses plan.json when present, otherwise the <device>-<address>.txt
// convention. A schema-2 backup summary.json, when present, binds each
// selection to its collector result. Only successful matching receipts can
// authorize reading a file. Directories without a summary use file metadata.
func Open(ctx context.Context, dir string) (*Directory, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// Bind the plan, receipts and subsequent file reads to the same batch
	// even if a concurrent collector publishes a new latest link.
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	if filepath.Base(root) == "latest" {
		if _, err := os.Readlink(filepath.Join(root, "backup")); err == nil {
			root, err = filepath.EvalSymlinks(filepath.Join(root, "backup"))
			if err != nil {
				return nil, err
			}
		}
	}
	entries, rs, err := manifest(ctx, root)
	if err != nil {
		return nil, err
	}
	hostCount := make(map[netip.Addr]int)
	fileCount := make(map[string]int)
	for _, e := range entries {
		if e.Host.IsValid() {
			hostCount[e.Host]++
		}
		if localName(e.File) {
			fileCount[e.File]++
		}
	}
	d := &Directory{root: root, byHost: make(map[netip.Addr]int), records: make([]Record, 0, len(entries))}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r := Record{Entry: e}
		switch {
		case !e.Host.IsValid():
			r.Status, r.Reason = StatusInvalid, "invalid_host"
		case hostCount[e.Host] > 1:
			r.Status, r.Reason = StatusConflict, "duplicate_host"
		case !localName(e.File):
			r.Status, r.Reason = StatusInvalid, "invalid_filename"
		case fileCount[e.File] > 1:
			r.Status, r.Reason = StatusConflict, "duplicate_file"
		default:
			r = rs.record(root, e)
		}
		d.addRecord(r)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d, nil
}

// WithInventory reconciles a batch's companion inventory with its archived targets.
// Conflicting rows keep their recorded identity and cannot be read. An older
// manifest without embedded identity may be enriched by a matching companion row.
func (d *Directory) WithInventory(inv *device.Inventory) (*Directory, error) {
	if inv.Len() != len(d.records) {
		return nil, fmt.Errorf("%w: inconsistent batch inventory size", fs.ErrInvalid)
	}
	out := &Directory{root: d.root, byHost: make(map[netip.Addr]int), records: make([]Record, 0, len(d.records))}
	for _, r := range d.records {
		member, ok := inv.ByAddr(r.Host)
		switch {
		case !ok || !r.matchesCompanion(member):
			r.Status, r.Reason = StatusConflict, "inventory_identity"
		case r.identity == nil:
			r.identity = &member
		}
		out.addRecord(r)
	}
	return out, nil
}

// Read returns text and modification time from the same regular file. A
// missing or conflicting selection has found=false. Any receipt size or
// digest mismatch returns ErrIntegrity and no bytes.
func (d *Directory) Read(ctx context.Context, host netip.Addr, limit int64) (string, time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", time.Time{}, false, err
	}
	i, ok := d.byHost[host.Unmap()]
	if !ok {
		return "", time.Time{}, false, nil
	}
	r := d.records[i]
	body, at, err := d.readRecord(ctx, r, limit)
	return string(body), at, err == nil, err
}

func manifest(ctx context.Context, root string) ([]Entry, receipts, error) {
	body, _, err := read(ctx, root, "plan.json", manifestLimit)
	if errors.Is(err, fs.ErrNotExist) {
		entries, rs, found, err := operatorReport(ctx, root)
		if found || err != nil {
			return entries, rs, err
		}
		entries, err = scan(ctx, root)
		if err != nil {
			return nil, receipts{}, err
		}
		rs, err = loadReceipts(ctx, root)
		return entries, rs, err
	}
	if err != nil {
		return nil, receipts{}, err
	}
	var plan struct {
		Selected []Selection
	}
	if err := json.Unmarshal(body, &plan); err != nil || plan.Selected == nil {
		return nil, receipts{}, fmt.Errorf("%w: plan.json", fs.ErrInvalid)
	}
	entries := make([]Entry, 0, len(plan.Selected))
	for _, s := range plan.Selected {
		addr, _ := netip.ParseAddr(s.Host)
		if d := s.Identity; d != nil && (d.Mgmt.Unmap() != addr.Unmap() || d.Name != s.Name || cmp.Or(d.Vendor, d.Platform) != s.Vendor) {
			return nil, receipts{}, fmt.Errorf("%w: plan.json: inconsistent device identity", fs.ErrInvalid)
		}
		entries = append(entries, Entry{Host: addr.Unmap(), Name: s.Name, Vendor: s.Vendor, File: s.File, identity: s.Identity})
	}
	rs, err := loadReceipts(ctx, root)
	return entries, rs, err
}

func localName(s string) bool {
	return filepath.IsLocal(s) && filepath.Base(s) == s && s != "." && s != "plan.json" && s != "summary.json" && s != "report.json" &&
		!strings.ContainsAny(s, "\\\x00")
}

func scan(ctx context.Context, root string) ([]Entry, error) {
	files, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ext := strings.ToLower(filepath.Ext(f.Name()))
		if (ext != ".txt" && ext != ".cfg" && ext != ".conf") || !f.Type().IsRegular() {
			continue
		}
		stem := strings.TrimSuffix(f.Name(), filepath.Ext(f.Name()))
		host, err := netip.ParseAddr(stem)
		name := ""
		if err != nil {
			i := strings.LastIndexByte(stem, '-')
			if i <= 0 {
				continue
			}
			host, err = netip.ParseAddr(stem[i+1:])
			name = stem[:i]
		}
		if err == nil {
			entries = append(entries, Entry{Host: host.Unmap(), Name: name, File: f.Name()})
		}
	}
	return entries, nil
}

// Observations identifies the immutable source, its time window and the rows
// used by a report. Missing or conflicting selections have no observation time.
type Observations struct {
	Path    string    `json:"path"`
	Oldest  time.Time `json:"oldest,omitzero"`
	Newest  time.Time `json:"newest,omitzero"`
	Counts  Counts    `json:"counts"`
	Records []Record  `json:"records"`
}

// Observations filters before calculating the bounds. A nil predicate selects every row.
func (d *Directory) Observations(include func(Record) bool) Observations {
	o := Observations{Path: d.root, Records: []Record{}}
	for _, r := range d.records {
		if include != nil && !include(r) {
			continue
		}
		o.add(r)
	}
	return o
}

func (o *Observations) add(r Record) {
	o.Records = append(o.Records, r)
	o.Counts.Add(r.Status)
	if r.Status != StatusAvailable || r.CapturedAt.IsZero() {
		return
	}
	if o.Oldest.IsZero() || r.CapturedAt.Before(o.Oldest) {
		o.Oldest = r.CapturedAt
	}
	if r.CapturedAt.After(o.Newest) {
		o.Newest = r.CapturedAt
	}
}

func (d *Directory) readRecord(ctx context.Context, r Record, limit int64) ([]byte, time.Time, error) {
	body, at, err := read(ctx, d.root, r.File, limit)
	if err != nil {
		return nil, time.Time{}, err
	}
	if r.Digest != "" && (int64(len(body)) != r.Bytes || string(evidence.DigestOf(body)) != r.Digest) {
		return nil, time.Time{}, ErrIntegrity
	}
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, err
	}
	if r.Digest != "" && !r.CapturedAt.IsZero() {
		at = r.CapturedAt
	}
	return body, at, nil
}

// Matches checks the recorded identity against a selected inventory member.
// Legacy backups identify a device by address, name and vendor when present.
func (e Entry) Matches(d device.Device) bool {
	if e.Host != d.Mgmt.Unmap() {
		return false
	}
	if e.identity != nil {
		return e.identity.Normalize().ID == d.Normalize().ID && e.identity.Platform == d.Platform && e.identity.Labels["view"] == d.Labels["view"]
	}
	return d.Labels["view"] == "" && (e.Name == "" || strings.EqualFold(e.Name, d.Name) || strings.EqualFold(e.Name, d.ID)) && (e.Vendor == "" || strings.EqualFold(e.Vendor, d.Vendor) || strings.EqualFold(e.Vendor, d.Platform))
}

func (d *Directory) addRecord(r Record) {
	if r.Status == StatusAvailable {
		d.byHost[r.Host] = len(d.records)
	}
	d.records = append(d.records, r)
	d.counts.Add(r.Status)
}

func (e Entry) matchesCompanion(member device.Device) bool {
	if member.Mgmt.Unmap() != e.Host {
		return false
	}
	if e.identity == nil {
		return (e.Name == "" || e.Name == member.Name) && (e.Vendor == "" || strings.EqualFold(e.Vendor, cmp.Or(member.Vendor, member.Platform)))
	}
	archived := e.Device().Normalize()
	return archived.ID == member.ID && archived.Name == member.Name && archived.Platform == member.Platform &&
		archived.Vendor == member.Vendor && archived.Model == member.Model && archived.Version == member.Version &&
		archived.Site == member.Site && archived.Role == member.Role && maps.Equal(archived.Labels, member.Labels)
}
