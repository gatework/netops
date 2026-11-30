// Package backup indexes offline device configuration files without modifying them.
package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gatework/netops/evidence"
)

// Entry identifies a configuration in its source directory.
type Entry struct {
	Host               netip.Addr
	Name, Vendor, File string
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

	Status Status
	// Reason is a stable code. Collector diagnostic text is never exposed.
	Reason string
	// CapturedAt is the collector's completion time, or the file modification
	// time for a legacy directory. Digest is the collector's SHA-256 when
	// provided. Bytes is the expected length for available records.
	CapturedAt time.Time
	Digest     string
	Bytes      int64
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
	entries, err := selections(ctx, root)
	if err != nil {
		return nil, err
	}
	receipts, err := loadReceipts(ctx, root)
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
			r = receipts.record(root, e)
		}
		if r.Status == StatusAvailable {
			d.byHost[r.Host] = len(d.records)
		}
		d.records = append(d.records, r)
		d.counts.Add(r.Status)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return d, nil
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
	body, at, err := read(ctx, d.root, r.File, limit)
	if err != nil {
		return "", time.Time{}, false, err
	}
	if r.Digest != "" && (int64(len(body)) != r.Bytes || string(evidence.DigestOf(body)) != r.Digest) {
		return "", time.Time{}, false, ErrIntegrity
	}
	if err := ctx.Err(); err != nil {
		return "", time.Time{}, false, err
	}
	return string(body), at, true, nil
}

func selections(ctx context.Context, root string) ([]Entry, error) {
	body, _, err := read(ctx, root, "plan.json", manifestLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return scan(ctx, root)
	}
	if err != nil {
		return nil, err
	}
	var plan struct {
		Selected []struct {
			Host, Name, Vendor string
			File               string `json:"backup_filename"`
		}
	}
	if err := json.Unmarshal(body, &plan); err != nil || plan.Selected == nil {
		return nil, fmt.Errorf("%w: plan.json", fs.ErrInvalid)
	}
	entries := make([]Entry, 0, len(plan.Selected))
	for _, s := range plan.Selected {
		addr, _ := netip.ParseAddr(s.Host)
		entries = append(entries, Entry{Host: addr.Unmap(), Name: s.Name, Vendor: s.Vendor, File: s.File})
	}
	return entries, nil
}

func localName(s string) bool {
	return filepath.IsLocal(s) && filepath.Base(s) == s && s != "." && s != "plan.json" && s != "summary.json" &&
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
		stem, ok := strings.CutSuffix(f.Name(), ".txt")
		if !ok || !f.Type().IsRegular() {
			continue
		}
		i := strings.LastIndexByte(stem, '-')
		if i <= 0 {
			continue
		}
		host, err := netip.ParseAddr(stem[i+1:])
		if err == nil {
			entries = append(entries, Entry{Host: host.Unmap(), Name: stem[:i], File: f.Name()})
		}
	}
	return entries, nil
}
