// Package replay exposes bounded, pinned evidence and explicit refresh operations.
// Providers own command selection, parsing and the public row type.
package replay

import (
	"context"
	"slices"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store/environment"
)

// Request holds one private member from the specified immutable batch.
type Request struct {
	proofs           []cache.CommandReceipt
	Ref              environment.CollectionRef
	Path             string
	Member           environment.Member
	DeviceKey, Table string
	Limit, Offset    int
}

// Proofs returns the verified command receipts in original capture order.
func (r Request) Proofs() []cache.CommandReceipt { return slices.Clone(r.proofs) }

// Reference returns an observation ID for a verified one-based capture step.
// An unsuccessful step can never be promoted into supporting evidence.
func (r Request) Reference(step int) (string, bool) {
	if step < 1 || step > len(r.proofs) || r.Member.Receipt.IdentityConflict() {
		return "", false
	}
	p := r.proofs[step-1]
	if p.Failure != "" || !p.Source.Available() || p.ObservedAt.IsZero() || p.ObservedAt.After(time.Now()) {
		return "", false
	}
	return environment.ObservationID(r.Ref.ID, r.DeviceKey, step-1), true
}

// Page contains the requested slice and the total before applying pagination.
// Only observation identifiers and public gap codes belong in Evidence and Gaps.
type Page[T any] struct {
	Rows     []T
	Total    int
	Gaps     []string
	Evidence []string
}

// Add counts all valid rows but retains only the requested page.
func (p *Page[T]) Add(req Request, row T) {
	if p.Total >= req.Offset && len(p.Rows) < req.Limit {
		p.Rows = append(p.Rows, row)
	}
	p.Total++
}

// Paginate slices a stable, ordered projection.
func Paginate[T any](req Request, rows []T) Page[T] {
	start := min(max(0, req.Offset), len(rows))
	return Page[T]{Rows: rows[start : start+min(max(0, req.Limit), len(rows)-start)], Total: len(rows)}
}

// Select admits only uniquely attested commands, preserving original sequence
// numbers in observation IDs even if the requested order differs.
func (r Request) Select(commands []string) (capture.Capture, []string, []string) {
	c := r.Member.Capture
	out := c
	out.Outputs = nil
	if r.Member.Receipt.IdentityConflict() {
		return out, nil, []string{"identity_mismatch"}
	}
	proofs := r.proofs
	var err error
	if proofs == nil {
		proofs, err = environment.MatchCommands(r.Member.Receipt, c)
	}
	if err != nil || len(proofs) != len(c.Outputs) || r.Member.Receipt.DeviceKey() != r.DeviceKey {
		return out, nil, []string{"receipt_unverified"}
	}
	positions := make(map[string]int, len(c.Outputs))
	for i, o := range c.Outputs {
		if _, ok := positions[o.Command]; ok {
			positions[o.Command] = -1
		} else {
			positions[o.Command] = i
		}
	}
	var ids, gaps []string
	for _, cmd := range commands {
		i, ok := positions[cmd]
		switch {
		case !ok:
			gaps = append(gaps, "command_missing")
		case i < 0:
			gaps = append(gaps, "command_ambiguous")
		case !c.Outputs[i].OK():
			gaps = append(gaps, "command_failed")
		case proofs[i].ObservedAt.IsZero() || proofs[i].ObservedAt.After(time.Now()):
			gaps = append(gaps, "time_unverified")
		case !proofs[i].Source.Available():
			gaps = append(gaps, "source_unverified")
		default:
			if proofs[i].Source == cache.SourceFallback {
				gaps = append(gaps, "fallback_evidence")
			}
			out.Outputs = append(out.Outputs, c.Outputs[i])
			ids = append(ids, environment.ObservationID(r.Ref.ID, r.DeviceKey, i))
		}
		delete(positions, cmd)
	}
	return out, ids, gaps
}

type observation struct {
	Identity   cache.IdentityStatus `json:"identity,omitempty"`
	ID         string               `json:"observation_id"`
	Source     cache.Source         `json:"source"`
	ObservedAt time.Time            `json:"observed_at"`
}

type modelResult[T any] struct {
	Observations []observation `json:"observations"`
	Environment  string        `json:"environment"`
	Module       string        `json:"module"`
	CollectionID string        `json:"collection_id"`
	DeviceKey    string        `json:"device_key"`
	Table        string        `json:"table"`
	Source       string        `json:"source,omitempty"`
	Rows         []T           `json:"rows"`
	Total        int           `json:"total"`
	Offset       int           `json:"offset"`
	Limit        int           `json:"limit"`
	NextOffset   int           `json:"next_offset,omitempty"`
}

// Model binds the provider's pure projection. The first table is the default.
func Model[T any](module, description, name string, bound bool, tables []string, decode func(context.Context, Request) (Page[T], error)) operator.Operation {
	tables = slices.Clone(tables)
	return operation(scope{module, name, bound}, "model", description, "read", tableFields(tables), []string{"collection_id", "device_key"}, func(ctx context.Context, q query) (modelResult[T], []string, []string, error) {
		return project(ctx, q, tables, decode)
	})
}

type rebuilt[T any] struct {
	modelResult[T]
	ParserVersion string `json:"parser_version"`
}

// Reproject runs an explicitly selected, versioned decoder against the original
// pinned member. It neither reads a stored projection nor writes a new one.
func Reproject[T any](module, description, name string, bound bool, version string, tables []string, decode func(context.Context, Request) (Page[T], error)) operator.Operation {
	tables = slices.Clone(tables)
	checked := func(ctx context.Context, req Request) (Page[T], error) {
		if version == "" {
			return Page[T]{}, operator.ErrResult
		}
		if !req.attested() {
			return Page[T]{Gaps: []string{"receipt_unverified"}}, nil
		}
		return decode(ctx, req)
	}
	return operation(scope{module, name, bound}, "reproject", description, "read", tableFields(tables), []string{"collection_id", "device_key"}, func(ctx context.Context, q query) (rebuilt[T], []string, []string, error) {
		page, ids, gaps, err := project(ctx, q, tables, checked)
		return rebuilt[T]{page, version}, ids, gaps, err
	})
}

func (r Request) attested() bool {
	if len(r.proofs) == 0 || !r.Member.Receipt.Source.Available() {
		return false
	}
	now := time.Now()
	for _, p := range r.proofs {
		if p.Failure == "" && (!p.Source.Available() || p.ObservedAt.IsZero() || p.ObservedAt.After(now)) {
			return false
		}
	}
	return true
}

func tableFields(tables []string) object {
	return object{"collection_id": identifier(), "device_key": identifier(), "table": object{"type": "string", "enum": tables, "default": tables[0]}, "limit": limitSchema(), "offset": object{"type": "integer", "minimum": 0, "maximum": 2147483647}}
}

func project[T any](ctx context.Context, q query, tables []string, decode func(context.Context, Request) (Page[T], error)) (modelResult[T], []string, []string, error) {
	if q.Table == "" {
		q.Table = tables[0]
	}
	out := modelResult[T]{Environment: q.Environment, Module: q.Module, CollectionID: q.ID, DeviceKey: q.DeviceKey, Table: q.Table, Limit: q.Limit, Offset: q.Offset, Rows: []T{}, Observations: []observation{}}
	m, err := environment.PinnedMember(ctx, q.path, q.CollectionRef, q.DeviceKey)
	if err != nil {
		return out, nil, nil, err
	}
	// A private pinned read preserves contradictions for investigation.
	// They must not reach any public table, even through a custom decoder.
	if m.Receipt.IdentityConflict() {
		return out, nil, []string{"identity_mismatch"}, nil
	}
	if m.Receipt.Source.Available() {
		out.Source = string(m.Receipt.Source)
	}
	req := Request{Ref: q.CollectionRef, Path: q.path, Member: m.Member, proofs: m.Proofs, DeviceKey: q.DeviceKey, Table: q.Table, Limit: q.Limit, Offset: q.Offset}
	page, err := decode(ctx, req)
	if err != nil {
		return out, nil, nil, err
	}
	if len(page.Rows) != min(req.Limit, max(0, page.Total-req.Offset)) || page.Total < 0 {
		return out, nil, nil, operator.ErrResult
	}
	if err := out.attachEvidence(page.Evidence, m.Proofs); err != nil {
		return out, nil, nil, err
	}
	if len(page.Rows) > 0 && len(page.Evidence) == 0 && len(page.Gaps) == 0 {
		page.Gaps = append(page.Gaps, "missing_observation")
	}
	if !m.Receipt.Source.Available() {
		page.Gaps = append(page.Gaps, "source_unverified")
	}
	if m.Receipt.Source == cache.SourceFallback || slices.ContainsFunc(out.Observations, func(o observation) bool { return o.Source == cache.SourceFallback }) {
		page.Gaps = append(page.Gaps, "fallback_evidence")
	}
	out.Total = page.Total
	if page.Rows != nil {
		out.Rows = page.Rows
	}
	if q.Offset+len(page.Rows) < page.Total {
		out.NextOffset = q.Offset + len(page.Rows)
	}
	if m.Receipt.Failure != "" || m.Receipt.StorageFailure != "" || m.Receipt.CloseFailure != "" {
		page.Gaps = append(page.Gaps, "member_incomplete")
	}
	return out, append([]string{q.ID}, page.Evidence...), page.Gaps, nil
}

func (out *modelResult[T]) attachEvidence(ids []string, proofs []cache.CommandReceipt) error {
	if len(ids) == 0 {
		return nil
	}
	sources := make(map[string]cache.CommandReceipt, len(proofs))
	for i, proof := range proofs {
		sources[environment.ObservationID(out.CollectionID, out.DeviceKey, i)] = proof
	}
	for _, id := range ids {
		proof, ok := sources[id]
		if !ok || !proof.Source.Available() || proof.ObservedAt.IsZero() || proof.ObservedAt.After(time.Now()) || proof.Failure != "" {
			return operator.ErrResult
		}
		out.Observations = append(out.Observations, observation{ID: id, Source: proof.Source, ObservedAt: proof.ObservedAt.UTC(), Identity: proof.Identity})
		delete(sources, id)
	}
	return nil
}
