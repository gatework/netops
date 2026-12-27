package backup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"strings"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
)

// Selection binds a device identity to one local configuration filename.
type Selection struct {
	Host     string         `json:"host"`
	Name     string         `json:"name"`
	Vendor   string         `json:"vendor"`
	File     string         `json:"backup_filename"`
	Identity *device.Device `json:"device,omitempty"`
}

// FileReceipt is the final outcome of an attempt to acquire one configuration.
type FileReceipt struct {
	Selection
	SessionIdentity cache.IdentityStatus `json:"identity,omitempty"`
	CollectionID    string               `json:"collection_id,omitempty"`
	Status          string               `json:"status"`
	TimeBasis       string               `json:"time_basis,omitempty"`
	Format          string               `json:"format,omitempty"`
	Path            string               `json:"path,omitempty"`
	Bytes           int                  `json:"bytes"`
	Digest          evidence.Digest      `json:"sha256,omitempty"`
	Finished        time.Time            `json:"finished_at,omitzero"`
	Source          cache.Source         `json:"source,omitempty"`
	Code            string               `json:"error_code,omitempty"`
	// Durable reports whether Save synchronized both the file and its directory entry.
	Durable bool `json:"-"`
}

// Target assigns a bounded hostname-IP.txt basename; the address distinguishes duplicate names.
func Target(d device.Device) Selection {
	d = d.Normalize()
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		default:
			return '_'
		}
	}, d.Name)
	name = strings.Trim(name, ".")
	addr := url.PathEscape(d.Mgmt.String())
	n := min(len(name), max(0, 255-len(addr)-len("-.txt")))
	return Selection{Host: d.Mgmt.String(), Name: d.Name, Vendor: cmp.Or(d.Vendor, d.Platform), File: cmp.Or(name[:n], "config") + "-" + addr + ".txt", Identity: &d}
}

// Begin writes a fail-closed manifest before the first configuration is written.
func Begin(ctx context.Context, s *store.Store, ds []device.Device) error {
	rows := make([]Selection, 0, len(ds))
	for _, d := range ds {
		rows = append(rows, Target(d))
	}
	if err := writeSummary(ctx, s, []FileReceipt{}, false); err != nil {
		return err
	}
	_, err := s.WriteJSONLimit(ctx, "plan.json", struct {
		Selected []Selection `json:"selected"`
	}{rows}, manifestLimit)
	return err
}

// Finish publishes the terminal receipts. Readers verify length and SHA-256.
func Finish(ctx context.Context, s *store.Store, rows []FileReceipt) error {
	return writeSummary(ctx, s, rows, true)
}

func writeSummary(ctx context.Context, s *store.Store, rows []FileReceipt, final bool) error {
	_, err := s.WriteJSONLimit(ctx, "summary.json", struct {
		Version int           `json:"schema_version"`
		Mode    string        `json:"mode"`
		Devices []FileReceipt `json:"devices"`
		Final   bool          `json:"final"`
	}{2, "backup", rows, final}, manifestLimit)
	return err
}

// Save records the original observation time, including when reusing a verified backup.
func Save(ctx context.Context, s *store.Store, d device.Device, body []byte, at time.Time, source cache.Source) (FileReceipt, error) {
	if len(body) > configLimit {
		return FileReceipt{}, store.ErrUnsafe
	}
	row := FileReceipt{Selection: Target(d), Format: "text", Status: "backed_up", Finished: at.UTC(), Source: source, Bytes: len(body), Digest: evidence.DigestOf(body)}
	row.Path = row.File
	written, err := s.Write(ctx, row.File, body)
	row.Durable = written.Durable
	return row, err
}

// Reuse returns verified, matching evidence inside the explicitly allowed window.
func (d *Directory) Reuse(ctx context.Context, target device.Device, now time.Time, maxAge time.Duration) (string, time.Time, bool, error) {
	r, ok := d.reusable(target, now, maxAge)
	if !ok {
		return "", time.Time{}, false, nil
	}
	return d.Read(ctx, r.Host, configLimit)
}

// ReuseVerified also requires a successful session identity witness. The
// returned record carries the original physical collection and timestamp.
func (d *Directory) ReuseVerified(ctx context.Context, target device.Device, now time.Time, maxAge time.Duration) (string, Record, bool, error) {
	r, ok := d.reusable(target, now, maxAge)
	if !ok || r.SessionIdentity != cache.IdentityMatched || r.CollectionID == "" || (r.Source != cache.SourceCollected && r.Source != cache.SourceReused) {
		return "", Record{}, false, nil
	}
	text, _, found, err := d.Read(ctx, r.Host, configLimit)
	return text, r, found, err
}

func (d *Directory) reusable(target device.Device, now time.Time, maxAge time.Duration) (Record, bool) {
	if d == nil || maxAge <= 0 {
		return Record{}, false
	}
	i, ok := d.byHost[target.Mgmt.Unmap()]
	if !ok {
		return Record{}, false
	}
	r := d.records[i]
	if r.Status != StatusAvailable || !r.identityVerified || !r.matchesTarget(target) || r.TimeBasis != timeObservation || r.Digest == "" || r.CapturedAt.IsZero() || r.CapturedAt.After(now) || now.Sub(r.CapturedAt) > maxAge {
		return Record{}, false
	}
	return r, true
}

func (e Entry) matchesTarget(d device.Device) bool {
	return e.Matches(d) && e.Name == d.Name && strings.EqualFold(e.Vendor, cmp.Or(d.Vendor, d.Platform))
}

// LatestAttempt returns the newest terminal configuration batch, including
// a batch in which every device failed. Older schema-2 batches with receipts qualify.
func LatestAttempt(ctx context.Context, root string) (string, error) {
	return store.LatestBatch(root, func(dir string) (bool, error) {
		body, _, err := read(ctx, dir, "summary.json", manifestLimit)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		var summary struct {
			Version int `json:"schema_version"`
			Mode    string
			Final   *bool
			Devices []json.RawMessage
		}
		if err := json.Unmarshal(body, &summary); err != nil {
			return false, err
		}
		if summary.Version != 2 || summary.Mode != "backup" {
			return false, nil
		}
		if summary.Final != nil {
			return *summary.Final, nil
		}
		return len(summary.Devices) > 0, nil
	})
}
