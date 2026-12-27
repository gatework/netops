package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

const (
	timeObservation = "observation"
	timeBatch       = "batch_generated"
	timeFile        = "file_mtime"
)

type receipt struct {
	SessionIdentity    cache.IdentityStatus `json:"identity,omitempty"`
	CollectionID       string               `json:"collection_id,omitempty"`
	Identity           *device.Device       `json:"device"`
	Source             cache.Source
	Format             string
	TimeBasis          string `json:"time_basis"`
	Host, Name, Vendor string
	Status, Path       string
	Bytes              *int64
	Digest             string `json:"sha256"`
	FinishedAt         string `json:"finished_at"`
	ErrorCode          string `json:"error_code"`
}

// A nil index denotes legacy filesystem evidence. A present invalid summary
// is never downgraded to legacy evidence.
type receipts struct {
	invalid bool
	byHost  map[netip.Addr]receipt
	dupes   map[netip.Addr]bool
}

func loadReceipts(ctx context.Context, root string) (receipts, error) {
	body, _, err := read(ctx, root, "summary.json", manifestLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return receipts{}, nil
	}
	if err != nil {
		// Keep the whole selection visible when the summary is unreadable.
		// A cancellation still aborts the operation.
		return receipts{invalid: true}, ctx.Err()
	}
	var summary struct {
		Version int `json:"schema_version"`
		Mode    string
		Devices []json.RawMessage
	}
	if json.Unmarshal(body, &summary) != nil || summary.Version != 2 ||
		summary.Mode != "backup" || summary.Devices == nil {
		return receipts{invalid: true}, ctx.Err()
	}
	rs := receipts{byHost: make(map[netip.Addr]receipt), dupes: make(map[netip.Addr]bool)}
	for _, row := range summary.Devices {
		if err := ctx.Err(); err != nil {
			return receipts{}, err
		}
		var r receipt
		if err := json.Unmarshal(row, &r); err != nil {
			// Unmarshal recovers valid fields after a type error. A malformed
			// receipt for a known host must still block another claimant.
			r.Status = ""
		}
		addr, err := netip.ParseAddr(r.Host)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		if _, exists := rs.byHost[addr]; exists {
			rs.dupes[addr] = true
		}
		rs.byHost[addr] = r
	}
	return rs, nil
}

func (rs receipts) record(root string, e Entry) Record {
	r := Record{Entry: e}
	if rs.invalid {
		r.Status, r.Reason = StatusInvalid, "invalid_summary"
		return r
	}
	if rs.byHost != nil {
		r = rs.match(e)
		if r.Status != StatusAvailable {
			return r
		}
	}
	info, err := os.Lstat(filepath.Join(root, e.File))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.Status, r.Reason = StatusMissing, "file_missing"
	case err != nil:
		r.Status, r.Reason = StatusInvalid, "file_unreadable"
	case !info.Mode().IsRegular():
		r.Status, r.Reason = StatusInvalid, "invalid_file"
	case r.Digest != "" && info.Size() != r.Bytes:
		r.Status, r.Reason = StatusInvalid, "integrity_mismatch"
	default:
		r.Status = StatusAvailable
		if r.Digest == "" {
			r.Bytes, r.CapturedAt, r.TimeBasis = info.Size(), info.ModTime(), timeFile
		}
	}
	return r
}

func (rs receipts) match(e Entry) Record {
	r := Record{Entry: e}
	row, ok := rs.byHost[e.Host]
	switch {
	case rs.dupes[e.Host]:
		r.Status, r.Reason = StatusConflict, "duplicate_receipt"
	case !ok:
		r.Status, r.Reason = StatusMissing, "receipt_missing"
	case (e.Name != "" && e.Name != row.Name) || (e.Vendor != "" && e.Vendor != row.Vendor):
		r.Status, r.Reason = StatusConflict, "receipt_identity"
	case row.Identity != nil && !e.matchesCompanion(row.Identity.Normalize()):
		r.Status, r.Reason = StatusConflict, "receipt_identity"
	default:
		return row.bind(e)
	}
	return r
}

func (row receipt) bind(e Entry) Record {
	r := Record{Entry: e}
	r.identityVerified = e.identity != nil && e.identity.ID != "" && row.Identity != nil && row.Identity.ID != ""
	switch {
	case row.SessionIdentity != "" && !row.SessionIdentity.Valid(), row.SessionIdentity == "" && row.CollectionID != "":
		r.Status, r.Reason = StatusInvalid, "invalid_receipt"
		return r
	case row.SessionIdentity == cache.IdentityMatched && (!r.identityVerified || row.CollectionID == ""):
		r.Status, r.Reason = StatusInvalid, "invalid_receipt"
		return r
	}
	r.SessionIdentity, r.CollectionID = row.SessionIdentity, row.CollectionID
	r.Source, r.Format = row.Source, row.Format
	if row.SessionIdentity == cache.IdentityMismatch {
		r.Status, r.Reason = StatusConflict, "identity_mismatch"
		return r
	}
	if row.SessionIdentity == cache.IdentityUnavailable && row.Status == "failed" && row.ErrorCode == string(failure.CodeIncomplete) {
		r.Status, r.Reason = StatusMissing, "identity_unavailable"
		return r
	}
	switch row.Status {
	case "backed_up":
		r.CapturedAt, _ = time.Parse(time.RFC3339Nano, row.FinishedAt)
		r.TimeBasis = row.TimeBasis
		if r.TimeBasis == "" {
			r.TimeBasis = timeObservation
		}
		if !matchesFile(row.Path, e.File) || row.Bytes == nil || *row.Bytes < 0 ||
			!evidence.Digest(row.Digest).Valid() || r.CapturedAt.IsZero() || row.ErrorCode != "" {
			r.Status, r.Reason = StatusInvalid, "invalid_receipt"
			return r
		}
		r.Status, r.Bytes, r.Digest = StatusAvailable, *row.Bytes, row.Digest
	case "missing", "invalid", "conflict":
		r.Status = Status(row.Status)
		r.Reason = collectorReason(row.ErrorCode)
	case "failed", "saved_with_error":
		r.Status, r.Reason = StatusMissing, collectorReason(row.ErrorCode)
	case "filtered", "unsupported_vendor", "sample_limit", "invalid_address", "remote_filename_collision", "skipped":
		r.Status, r.Reason = StatusMissing, "collection_skipped"
		if code := failure.Code(row.ErrorCode); code.Valid() {
			r.Reason = string(code)
		}
	default:
		r.Status, r.Reason = StatusInvalid, "invalid_receipt"
	}
	return r
}

// Collector paths may refer to the original machine. They identify the
// local planned filename but are never opened or reported.
func matchesFile(original, name string) bool {
	original = strings.ReplaceAll(original, "\\", "/")
	for part := range strings.SplitSeq(original, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return !strings.HasSuffix(original, "/") && !strings.ContainsRune(original, '\x00') && path.Base(original) == name
}

func collectorReason(code string) string {
	if failure.Code(code).Valid() {
		return code
	}
	// Only known collector codes can cross the reporting boundary. A new
	// code or a diagnostic supplied in this field is reduced to a class.
	switch code {
	case "file_missing", "file_unreadable", "integrity_mismatch", "identity_conflict", "duplicate_host", "duplicate_file", "invalid_host", "invalid_file", "file_not_text", "invalid_filename", "receipt_missing", "invalid_summary", "invalid_receipt", "duplicate_receipt", "receipt_identity", "collection_skipped", "login_timeout", "authentication_failed", "authentication_error", "command_timeout", "write_timeout",
		"connection_error", "connection_closed", "transport_error", "host_key_untrusted",
		"session_busy", "output_limit_exceeded", "unsupported_operation":
		return code
	default:
		return "collection_failed"
	}
}
