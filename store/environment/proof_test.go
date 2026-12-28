package environment_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/store/environment"
)

func TestEvaluationProofsRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	m := handoffMember(t)
	key := m.Receipt.DeviceKey()
	c := environment.NewCollection("example", time.Now().UTC())
	c.Finished = c.Started
	at := m.Capture.Outputs[0].RecordedAt
	ref := environment.CollectionRef{Environment: "lab", Module: c.Module, ID: c.ID}
	o := assess.Observation{DeviceKey: key, Rule: "capacity", Subject: "ports", Policy: "proofs", Status: "unknown",
		Evidence: []assess.Proof{
			{Dimension: "cdp", Quality: "missing"},
			{Dimension: "member", Quality: "complete", ObservationID: environment.ObservationID(c.ID, key, 0), ObservedAt: at},
		}}
	m.Index = func(ctx context.Context, tx *sql.Tx, id string) error {
		return environment.IndexEvaluation(ctx, tx, id, "frozen", []assess.Observation{o})
	}
	c.Devices = []environment.Member{m}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "lab.sqlite")
	if err := environment.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	got, err := environment.EvaluatedOutcomes(ctx, path, ref, "frozen", nil)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]assess.Observation{o}, got); diff != "" {
		t.Fatal(diff)
	}
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	index := func() error {
		return db.Write(ctx, func(tx *sql.Tx) error {
			return environment.IndexEvaluation(ctx, tx, c.ID, "invalid", []assess.Observation{o})
		})
	}
	o.Evidence[1].ObservedAt = at.Add(time.Nanosecond)
	if index() == nil {
		t.Fatal("accepted proof with wrong observation clock")
	}
	o.Evidence[1].ObservedAt = at
	o.ObservationID, o.ObservedAt, o.Status = o.Evidence[1].ObservationID, at, "pass"
	if index() == nil {
		t.Fatal("accepted pass with a missing proof")
	}
	o.Evidence[0] = o.Evidence[1]
	if index() == nil {
		t.Fatal("accepted duplicate proof")
	}
}
