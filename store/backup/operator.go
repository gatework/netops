package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"time"

	"github.com/gatework/netops/v2/device"
)

// operatorReport reads immutable reports produced before configuration batches
// had a plan/summary. Command transcripts and binary exports are never configs.
func operatorReport(ctx context.Context, root string) ([]Entry, receipts, bool, error) {
	body, _, err := read(ctx, root, "report.json", manifestLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, receipts{}, false, nil
	}
	if err != nil {
		return nil, receipts{}, true, err
	}
	var doc struct {
		Schema    string
		Generated time.Time
		Result    struct {
			Operation string
			Targets   []struct {
				Device         device.Device
				Status, Reason string
			}
			Artifacts []operatorArtifact
		}
	}
	if json.Unmarshal(body, &doc) != nil || (doc.Schema != "netops/v1" && doc.Schema != "netops.collect.v1" && doc.Schema != "netops.backup.run.v1") || (doc.Result.Operation != "backup.run" && doc.Result.Operation != "collect.configuration") || doc.Result.Targets == nil {
		return nil, receipts{}, true, fmt.Errorf("%w: report.json is not a configuration backup", fs.ErrInvalid)
	}
	rs := receipts{byHost: map[netip.Addr]receipt{}, dupes: map[netip.Addr]bool{}}
	var entries []Entry
	byID := make(map[string][]int)
	for i, a := range doc.Result.Artifacts {
		byID[a.Device] = append(byID[a.Device], i)
	}
	for _, t := range doc.Result.Targets {
		if err := ctx.Err(); err != nil {
			return nil, receipts{}, true, err
		}
		if t.Status == "filtered" || t.Status == "sample_limit" {
			continue
		}
		d := t.Device
		sel := Target(d)
		e := Entry{Host: d.Mgmt.Unmap(), Name: d.Name, Vendor: sel.Vendor, File: sel.File, identity: sel.Identity}
		r := receipt{Identity: &d, Name: d.Name, Host: sel.Host, Vendor: e.Vendor, Status: "failed", ErrorCode: t.Reason}
		if t.Status == "succeeded" {
			r.Status = ""
			if ids := byID[d.ID]; len(ids) == 1 {
				e, r = doc.Result.Artifacts[ids[0]].bind(e, r, doc.Generated)
			}
		}
		if _, ok := rs.byHost[e.Host]; ok {
			rs.dupes[e.Host] = true
		}
		rs.byHost[e.Host] = r
		entries = append(entries, e)
	}
	return entries, rs, true, nil
}

type operatorArtifact struct {
	Device, Path, Kind, SHA256 string
	Bytes                      *int64
	Durable                    bool
	ObservedAt                 time.Time `json:"observed_at"`
}

func (a operatorArtifact) bind(e Entry, r receipt, generated time.Time) (Entry, receipt) {
	if !a.Durable || a.Kind != "text" {
		return e, r
	}
	at := a.ObservedAt
	if at.IsZero() {
		r.TimeBasis = timeBatch
		at = generated
	}
	r.Format = a.Kind
	e.File = a.Path
	r.Status, r.Path, r.Bytes, r.Digest, r.FinishedAt = "backed_up", a.Path, a.Bytes, a.SHA256, at.Format(time.RFC3339Nano)
	return e, r
}
