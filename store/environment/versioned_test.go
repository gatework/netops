package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/assess"
	"github.com/gatework/netops/v2/store/environment"
)

func TestVersionedEvaluationSelection(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	m := handoffMember(t)
	key := m.Receipt.DeviceKey()
	c := environment.NewCollection("example", time.Now().UTC())
	c.Finished = c.Started
	ref := environment.CollectionRef{Environment: "lab", Module: c.Module, ID: c.ID}
	m.Index = func(ctx context.Context, tx *sql.Tx, id string) error {
		for _, p := range []string{"standard", "strict"} {
			row := assess.Observation{Rule: "reachable", Status: "unknown", Policy: p, DeviceKey: key, Subject: "link"}
			if err := environment.IndexEvaluation(ctx, tx, id, p, []assess.Observation{row}); err != nil {
				return err
			}
		}
		return nil
	}
	c.Devices = []environment.Member{m}
	if err := environment.Publish(ctx, root, "lab", c); err != nil {
		t.Fatal(err)
	}
	if _, err := environment.Outcomes(ctx, path, ref); !errors.Is(err, environment.ErrEvaluationRequired) {
		t.Fatal(err)
	}
	rows, err := environment.EvaluatedOutcomes(ctx, path, ref, "strict", []string{key})
	if err != nil || len(rows) != 1 || rows[0].Policy != "strict" {
		t.Fatal(rows, err)
	}
	if _, err := environment.EvaluatedOutcomes(ctx, path, ref, "strict", []string{}); !errors.Is(err, environment.ErrReplayUnavailable) {
		t.Fatal(err)
	}
}

func TestMemberIndexFailureRollsBackBatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	m := handoffMember(t)
	fail := errors.New("forced index failure")
	m.Index = func(context.Context, *sql.Tx, string) error { return fail }
	c := environment.NewCollection("example", time.Now().UTC())
	c.Devices = []environment.Member{m}
	if err := environment.Publish(ctx, root, "lab", c); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := environment.ListBatches(ctx, path, environment.CollectionRef{Environment: "lab", Module: c.Module}, 10)
	if err != nil || len(rows) > 0 {
		t.Fatal(rows, err)
	}
}

func TestEmptyEvaluationAndHeaderOwnership(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := handoffMember(t)
	key := m.Receipt.DeviceKey()
	now := time.Now().UTC()
	c := environment.Collection{Module: "unit", ID: "a", Started: now, Finished: now, Devices: []environment.Member{m}}
	for _, id := range []string{"a", "b"} {
		c.ID = id
		if err := db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	register := func(collection, id, policy string) error {
		return db.Write(ctx, func(tx *sql.Tx) error {
			return environment.RegisterEvaluation(ctx, tx, collection, id, policy)
		})
	}
	for range 2 {
		if err := register("a", "empty", "standard"); err != nil {
			t.Fatal(err)
		}
	}
	if register("a", "empty", "other") == nil || register("b", "empty", "standard") == nil || register("a", "empty", "") == nil {
		t.Fatal("changed evaluation ownership")
	}
	ref := environment.CollectionRef{Environment: "lab", Module: "unit", ID: "a"}
	rows, err := environment.OutcomesFor(ctx, path, ref, nil)
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("empty sole evaluation: %+v, %v", rows, err)
	}
	rows, err = environment.EvaluatedOutcomes(ctx, path, ref, "empty", []string{key})
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	for _, test := range []struct {
		id   string
		keys []string
	}{
		{"missing", nil}, {"empty", []string{}}, {"empty", []string{"unknown"}},
	} {
		if _, err := environment.EvaluatedOutcomes(ctx, path, ref, test.id, test.keys); !errors.Is(err, environment.ErrReplayUnavailable) {
			t.Fatal(err)
		}
	}
	row := assess.Observation{DeviceKey: key, Rule: "test", Subject: "link", Policy: "standard", Status: "unknown", SupportingAt: now}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		return environment.IndexEvaluation(ctx, tx, "a", "full", []assess.Observation{row})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := environment.OutcomesFor(ctx, path, ref, nil); !errors.Is(err, environment.ErrEvaluationRequired) {
		t.Fatal(err)
	}
	rows, err = environment.EvaluatedOutcomes(ctx, path, ref, "full", nil)
	if err != nil || len(rows) != 1 || !rows[0].SupportingAt.Equal(now) {
		t.Fatalf("support clock: %+v, %v", rows, err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		counts, err := environment.TransitionCounts(ctx, tx, "empty", "full")
		if err != nil {
			return err
		}
		if counts["incomparable"] != 1 {
			return errors.New("missing object treated as a pass")
		}
		_, err = environment.TransitionCounts(ctx, tx, "missing", "full")
		if !errors.Is(err, environment.ErrReplayUnavailable) {
			return errors.New("unknown evaluation treated as empty")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEvaluationHeaderRetention(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	path, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	d := handoffMember(t).Device
	old := historyFixture(d, now.AddDate(0, 0, -60), "old", "old", "cpu")
	for _, c := range []environment.Collection{old, historyFixture(d, now, "new", "new", "cpu")} {
		if err := db.Save(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	policy := environment.Retention{Modules: []string{"unit"}, FullDays: 7, DailyDays: 30}
	before, err := environment.PreviewHistory(ctx, path, "lab", policy, now)
	if err != nil || before.Candidates != 1 {
		t.Fatal(before, err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		return environment.RegisterEvaluation(ctx, tx, "old", "empty", "p")
	}); err != nil {
		t.Fatal(err)
	}
	after, err := environment.PreviewHistory(ctx, path, "lab", policy, now)
	if err != nil || before.Digest == after.Digest {
		t.Fatal("late evaluation missing from retention digest", err)
	}
	backup := filepath.Join(root, "backup.sqlite")
	if err := environment.Export(ctx, path, backup, true); err != nil {
		t.Fatal(err)
	}
	result, err := environment.PruneHistory(ctx, path, "lab", backup, policy, now, after.Digest)
	if err != nil || result.Removed != 1 {
		t.Fatal(result, err)
	}
	if err := environment.VerifyHistory(ctx, path, "lab"); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]int{path: 0, backup: 1} {
		var n int
		err := environment.Read(ctx, file, func(db *sql.DB) error {
			return db.QueryRowContext(ctx, "SELECT count(*) FROM private_evaluation_headers WHERE evaluation_id='empty'").Scan(&n)
		})
		if err != nil || n != want {
			t.Fatalf("retained %d, expected %d: %v", n, want, err)
		}
	}
}

func TestVersionedArchiveBeforeHeaders(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path, err := environment.Path(t.TempDir(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	db, err := environment.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	m := handoffMember(t)
	key := m.Receipt.DeviceKey()
	c := environment.Collection{ID: "historical", Module: "unit", Started: now, Finished: now, Devices: []environment.Member{m}}
	if err := db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE private_evaluations(
            evaluation_id TEXT NOT NULL,collection_id TEXT NOT NULL,policy TEXT NOT NULL,
            device_key TEXT NOT NULL,rule TEXT NOT NULL,subject TEXT NOT NULL,status TEXT NOT NULL,
            severity TEXT NOT NULL,observation_id TEXT,observed_at TEXT NOT NULL,
            PRIMARY KEY(evaluation_id,device_key,rule,subject),
            FOREIGN KEY(collection_id,device_key) REFERENCES members ON DELETE CASCADE
        ) WITHOUT ROWID`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO private_evaluations VALUES('original',?, 'standard',?,'link','port','unknown','high',NULL,'')`, c.ID, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ref := environment.CollectionRef{Environment: "lab", Module: c.Module, ID: c.ID}
	rows, err := environment.OutcomesFor(ctx, path, ref, []string{key})
	if err != nil || len(rows) != 1 || !rows[0].SupportingAt.IsZero() {
		t.Fatalf("legacy archive: %+v, %v", rows, err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		if err := environment.RegisterEvaluation(ctx, tx, c.ID, "empty", "new"); err != nil {
			return err
		}
		if err := environment.RegisterEvaluation(ctx, tx, c.ID, "original", "different"); err == nil {
			return errors.New("unbound historic policy")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := environment.OutcomesFor(ctx, path, ref, nil); !errors.Is(err, environment.ErrEvaluationRequired) {
		t.Fatal(err)
	}
	rows, err = environment.EvaluatedOutcomes(ctx, path, ref, "original", nil)
	if err != nil || len(rows) != 1 || rows[0].Policy != "standard" {
		t.Fatalf("legacy policy after migration: %+v, %v", rows, err)
	}
}
