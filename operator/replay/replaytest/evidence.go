package replaytest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/operator/replay"
)

// EvidenceFailures checks a single-command dimension in an otherwise valid
// request. Each mutation must produce a gap without leaking a stale model row.
func EvidenceFailures[T any](t *testing.T, req replay.Request, dim evidence.Dimension, decode func(context.Context, replay.Request) (replay.Page[T], error)) {
	t.Helper()
	i := slices.IndexFunc(req.Member.Receipt.Dimensions, func(d cache.DimensionReceipt) bool { return d.Dimension == dim })
	if i < 0 || len(req.Member.Receipt.Dimensions[i].Commands) != 1 {
		t.Fatal("fixture requires a single-command dimension")
	}
	command := req.Member.Receipt.Dimensions[i].Commands[0].Command
	pos := -1
	for j, out := range req.Member.Capture.Outputs {
		if out.Command == command {
			pos = j
		}
	}
	if pos < 0 {
		t.Fatal("fixture lacks a captured response")
	}
	for _, name := range []string{"missing", "unverified", "wrong_member", "unknown_platform", "failed_dimension", "not_collected", "foreign_dimension", "duplicate_dimension", "future", "untimed", "unavailable_source", "conflicting_time", "conflicting_source", "duplicate"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := req
			r.Member.Receipt = req.Member.Receipt.Clone()
			r.Member.Capture.Outputs = slices.Clone(req.Member.Capture.Outputs)
			breakWitness(&r, i, pos, name)
			page, err := decode(t.Context(), r)
			if err != nil || len(page.Gaps) == 0 || len(page.Rows) > 0 || page.Total != 0 {
				t.Fatalf("untrusted evidence: gaps=%d total=%d err=%v", len(page.Gaps), page.Total, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := decode(ctx, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled decode: %v", err)
	}
}

func breakWitness(r *replay.Request, i, pos int, name string) {
	rc, c := &r.Member.Receipt, &r.Member.Capture
	dim, out := &rc.Dimensions[i], &c.Outputs[pos]
	switch name {
	case "missing":
		c.Outputs = slices.Delete(c.Outputs, pos, pos+1)
		rc.Dimensions = slices.Delete(rc.Dimensions, i, i+1)
	case "unverified":
		out.Raw += "changed"
	case "wrong_member":
		r.DeviceKey = strings.Repeat("0", 64)
	case "unknown_platform":
		r.Member.Device.Platform = "unknown"
	case "failed_dimension":
		dim.Status = evidence.StatusFailed
	case "not_collected":
		dim.Status = evidence.StatusNotRequested
	case "foreign_dimension":
		dim.Dimension = "unrelated"
	case "duplicate_dimension":
		rc.Dimensions = append(rc.Dimensions, *dim)
	case "future", "untimed":
		var at time.Time
		if name == "future" {
			at = time.Now().Add(time.Hour)
		}
		out.RecordedAt, dim.ObservedAt, dim.Commands[0].ObservedAt = at, at, at
	case "conflicting_time":
		dim.ObservedAt = out.RecordedAt.Add(time.Minute)
	case "conflicting_source":
		dim.Source = cache.SourceStored
		if dim.Commands[0].Source == dim.Source {
			dim.Source = cache.SourceReused
		}
	case "unavailable_source":
		dim.Commands[0].Source = cache.SourceUnavailable
	case "duplicate":
		c.Outputs = append(c.Outputs, *out)
		dim.Commands = append(dim.Commands, dim.Commands[0])
	}
}
