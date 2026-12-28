package replay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store/environment"
)

type currentResult struct {
	Revision    string                       `json:"revision,omitempty"`
	Environment string                       `json:"environment"`
	Module      string                       `json:"module"`
	Rows        []environment.DimensionState `json:"rows"`
	Total       int                          `json:"total"`
	NextOffset  int                          `json:"next_offset,omitempty"`
}

func currentFields() object {
	return object{"device_key": identifier(), "limit": limitSchema(), "offset": object{"type": "integer", "minimum": 0, "maximum": 2147483647}, "dimension": object{"type": "array", "minItems": 1, "maxItems": 128, "items": identifier()}}
}

// RevisionedCurrent binds continuations to the entire selected set of
// attempts and effective observations. Operations includes it by default.
func RevisionedCurrent(module, name string, bound bool) operator.Operation {
	fields := currentFields()
	fields["revision"] = object{"type": "string", "pattern": "^[0-9a-f]{64}$"}
	return operation(scope{module, name, bound}, "current", "按设备键和维度查看最近尝试与有效证据。续页需携带 revision。", "read", fields, nil, loadCurrent)
}

func loadCurrent(ctx context.Context, q query) (currentResult, []string, []string, error) {
	out := currentResult{Environment: q.Environment, Module: q.Module, Rows: []environment.DimensionState{}}
	var dims []evidence.Dimension
	for _, name := range q.Dimension {
		dims = append(dims, evidence.Dimension(name))
	}
	var keys []string
	if q.DeviceKey != "" {
		keys = []string{q.DeviceKey}
	}
	rows, expected, err := environment.CurrentSelection(ctx, q.path, q.Environment, q.Module, keys, dims)
	if err != nil {
		return out, nil, nil, err
	}
	boundaries, err := environment.ReadBoundaries(ctx, q.changesRoot)
	if err != nil {
		return out, nil, nil, err
	}
	out.Total = len(rows)
	var refs, gaps []string
	// Completeness describes the selection, including rows on other pages.
	// Only the evidence references are page-local.
	// The store returns one row per (device, requested dimension).
	// Success on one device cannot fill a coverage gap on another.
	requested := make(map[evidence.Dimension]struct{}, len(dims))
	for _, dim := range dims {
		requested[dim] = struct{}{}
	}
	counts := make(map[string]int)
	incomplete := false
	for i := range rows {
		v := &rows[i]
		if reason := boundaries.Reason(v.DeviceKey, v.ObservedAt); reason != "" {
			gaps = append(gaps, reason)
			// Keep the attempt for auditing but withdraw the current reference.
			v.CollectionID, v.ObservedSource, v.Fallback = "", "", false
			v.ObservedAt = time.Time{}
		}
		counts[v.DeviceKey]++
		incomplete = incomplete || v.MemberFailure != "" || v.Fallback || !v.Status.Complete() || v.CollectionID == ""
	}
	missing := len(rows) == 0 || len(counts) < expected
	for _, count := range counts {
		if count < len(requested) {
			missing = true
			break
		}
	}
	if missing {
		gaps = append(gaps, "observation_unavailable")
	}
	if incomplete {
		gaps = append(gaps, "observation_incomplete")
	}
	// Bind the effective evidence after change boundaries have withdrawn stale references.
	if err := bindRevision(ctx, q, rows, expected, gaps, &out.Revision); err != nil {
		return out, nil, nil, err
	}
	end := min(q.Offset+q.Limit, len(rows))
	if end < len(rows) {
		out.NextOffset = end
	}
	for _, v := range rows[min(q.Offset, end):end] {
		out.Rows = append(out.Rows, v)
		refs = append(refs, v.AttemptID)
		if v.CollectionID != "" && v.CollectionID != v.AttemptID {
			refs = append(refs, v.CollectionID)
		}
	}
	slices.Sort(refs)
	return out, slices.Compact(refs), gaps, nil
}

func bindRevision(ctx context.Context, q query, rows []environment.DimensionState, expected int, gaps []string, revision *string) error {
	h := sha256.New()
	enc := json.NewEncoder(h)
	if enc.Encode([]any{"current/v1", q.Module, q.Environment, q.DeviceKey, q.Dimension, expected, gaps}) != nil {
		return operator.ErrResult
	}
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := enc.Encode(&rows[i]); err != nil {
			return operator.ErrResult
		}
	}
	*revision = hex.EncodeToString(h.Sum(nil))
	if q.Revision != "" && q.Revision != *revision {
		return operator.RevisionChanged()
	}
	if q.Offset > len(rows) {
		return operator.ErrArguments
	}
	return nil
}
