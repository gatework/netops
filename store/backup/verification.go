package backup

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"sync"
	"time"
)

const configLimit = 64 << 20

// Verification retains the outcome of each configuration read for one report.
// It keeps metadata only and is safe for concurrent device checks.
type Verification struct {
	directory *Directory
	mu        sync.Mutex
	checked   map[netip.Addr]Record
}

// Verification starts independent read accounting for an immutable source index.
func (d *Directory) Verification() *Verification {
	return &Verification{directory: d, checked: make(map[netip.Addr]Record)}
}

// Read returns the selected configuration and records the integrity and timestamp of those bytes.
func (v *Verification) Read(ctx context.Context, host netip.Addr) (string, Record, error) {
	if err := ctx.Err(); err != nil {
		return "", Record{}, err
	}
	i, ok := v.directory.byHost[host.Unmap()]
	if !ok {
		return "", Record{Status: StatusMissing, Reason: "file_missing"}, nil
	}
	body, r, err := v.verify(ctx, v.directory.records[i])
	return string(body), r, err
}

// Observations verifies selected configurations that this report has not read yet.
// A nil predicate retains every manifest row, including rows without a valid device identity.
func (v *Verification) Observations(ctx context.Context, include func(Record) bool) (Observations, error) {
	o := Observations{Path: v.directory.root, Records: []Record{}}
	for _, r := range v.directory.records {
		if err := ctx.Err(); err != nil {
			return Observations{}, err
		}
		if include != nil && !include(r) {
			continue
		}
		if r.Status == StatusAvailable {
			v.mu.Lock()
			checked, ok := v.checked[r.Host]
			v.mu.Unlock()
			if !ok {
				_, checked, _ = v.verify(ctx, r)
			}
			r = checked
		}
		if r.Status != StatusAvailable {
			r.CapturedAt = time.Time{}
			r.TimeBasis = ""
		}
		o.add(r)
	}
	return o, ctx.Err()
}

// VerifiedObservations verifies the readable configuration bodies before reporting their coverage.
func (d *Directory) VerifiedObservations(ctx context.Context, include func(Record) bool) (Observations, error) {
	return d.Verification().Observations(ctx, include)
}

func (v *Verification) verify(ctx context.Context, r Record) ([]byte, Record, error) {
	body, at, err := v.directory.readRecord(ctx, r, configLimit)
	switch {
	case err == nil:
		r.CapturedAt, r.Bytes = at, int64(len(body))
	case ctx.Err() != nil:
		return nil, Record{}, ctx.Err()
	case errors.Is(err, ErrIntegrity):
		r.Status, r.Reason = StatusInvalid, "integrity_mismatch"
	case errors.Is(err, fs.ErrNotExist):
		r.Status, r.Reason = StatusMissing, "file_missing"
	default:
		r.Status, r.Reason = StatusInvalid, "file_unreadable"
	}
	if err != nil {
		r.CapturedAt = time.Time{}
		r.TimeBasis = ""
	}
	v.mu.Lock()
	v.checked[r.Host] = r
	v.mu.Unlock()
	return body, r, err
}
