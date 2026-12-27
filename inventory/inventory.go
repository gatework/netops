package inventory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/store/disk"
)

// ErrInvalid reports an invalid inventory file or source configuration.
var ErrInvalid = errors.New("inventory: invalid")

// Source yields device records. Records are validated by Load.
type Source interface {
	Name() string
	Devices(ctx context.Context) ([]device.Device, Report, error)
}

// Report accounts for the records of one source.
type Report struct {
	Source      string         `json:"source"`
	Rows        int            `json:"rows"`
	Dropped     map[string]int `json:"dropped,omitempty"` // reason -> count
	CacheStatus CacheStatus    `json:"cache_status,omitempty"`
	FetchedAt   time.Time      `json:"fetched_at,omitzero"`
	RefreshErr  error          `json:"-" yaml:"-"`
	WriteErr    error          `json:"-" yaml:"-"`
	// Stale reports historical rows outside their reuse TTL.
	Stale bool `json:"stale,omitempty"`
}

func (r *Report) drop(reason string) {
	if r.Dropped == nil {
		r.Dropped = map[string]int{}
	}
	r.Dropped[reason]++
}

// Load reads every source and merges them in order. The returned reports
// cover each source plus the final validation.
func Load(ctx context.Context, sources ...Source) (*device.Inventory, []Report, device.Report, error) {
	var merged *device.Inventory
	var reports []Report
	var last device.Report
	for _, s := range sources {
		devices, rep, err := s.Devices(ctx)
		rep.Source = s.Name()
		reports = append(reports, rep)
		if err != nil {
			return nil, reports, last, fmt.Errorf("inventory: %s: %w", s.Name(), err)
		}
		inv, vr := device.New(devices)
		for _, rej := range vr.Rejected {
			reports[len(reports)-1].drop(string(rej.Reason))
		}
		merged = merged.Merge(inv)
		last = vr
	}
	if merged == nil {
		merged, last = device.New(nil)
	}
	return merged, reports, last, nil
}

// File is a static inventory document:
//
//	defaults: {platform: h3c_wireless, site: hq}
//	devices:
//	  - {name: ac1, mgmt: 192.0.2.1, role: ac}
type File struct {
	Defaults device.Device   `yaml:"defaults"`
	Devices  []device.Device `yaml:"devices"`
}

// ReadFile loads a static inventory and rejects ambiguous device identities.
func ReadFile(ctx context.Context, path string) (*device.Inventory, error) {
	var reader FileReader
	return reader.ReadFile(ctx, path)
}

// FileReader reuses one verified, immutable inventory per reader. Every call
// still reads and hashes the requested file. A missing or invalid replacement
// is an error, even if a previous version was valid. Its zero value is ready
// for concurrent use. Do not copy a FileReader after first use.
type FileReader struct {
	mu        sync.Mutex
	digest    string
	inventory *device.Inventory
}

// ReadFile loads a static inventory, sharing the YAML decode for identical
// bytes. The digest and decoded inventory are published together.
func (r *FileReader) ReadFile(ctx context.Context, path string) (*device.Inventory, error) {
	const maxInventoryBytes = 1 << 20
	body, digest, err := disk.ReadFile(ctx, path, maxInventoryBytes)
	if err != nil {
		return nil, fmt.Errorf("inventory %q: %w", path, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.inventory != nil && r.digest == digest {
		return r.inventory, nil
	}
	ds, err := DecodeFile(body)
	if err != nil {
		return nil, fmt.Errorf("inventory %q: %w", path, err)
	}
	inv, report := device.New(ds)
	if len(report.Rejected) > 0 {
		r := report.Rejected[0]
		return nil, fmt.Errorf("%w: %s: devices[%d]: %s (%s)", ErrInvalid, path, r.Index, r.Reason, r.ID)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.digest, r.inventory = digest, inv
	return inv, nil
}

// DecodeFile parses a static inventory strictly and applies the defaults
// to fields a device leaves empty.
func DecodeFile(body []byte) ([]device.Device, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: expected one YAML document", ErrInvalid)
	}
	out := make([]device.Device, len(f.Devices))
	for i, d := range f.Devices {
		if f.Defaults.ExecutionOwner != "" && d.ExecutionOwner != "" && d.ExecutionOwner != f.Defaults.ExecutionOwner {
			return nil, fmt.Errorf("%w: conflicting execution_owner at devices[%d]", ErrInvalid, i)
		}
		d.ExecutionOwner = cmpOr(d.ExecutionOwner, f.Defaults.ExecutionOwner)
		d.Platform = cmpOr(d.Platform, f.Defaults.Platform)
		d.Vendor = cmpOr(d.Vendor, f.Defaults.Vendor)
		d.Role = cmpOr(d.Role, f.Defaults.Role)
		d.Site = cmpOr(d.Site, f.Defaults.Site)
		labels := maps.Clone(f.Defaults.Labels)
		if labels == nil && len(d.Labels) > 0 {
			labels = map[string]string{}
		}
		maps.Copy(labels, d.Labels)
		d.Labels = labels
		out[i] = d
	}
	return out, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Static is an in-memory source, such as a decoded File.
type Static struct {
	Label   string
	Records []device.Device
}

// Name returns the label.
func (s Static) Name() string { return cmpOr(s.Label, "static") }

// Devices returns copies of the records.
func (s Static) Devices(context.Context) ([]device.Device, Report, error) {
	out := make([]device.Device, len(s.Records))
	for i, d := range s.Records {
		out[i] = d.Clone()
	}
	return out, Report{Rows: len(out)}, nil
}
