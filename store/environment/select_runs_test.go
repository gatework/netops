package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	env "github.com/gatework/netops/v2/store/environment"
)

func windowRuns(ctx context.Context, path string, sel device.Selector, from, until time.Time, limit int) ([]env.ObservedRun, bool, error) {
	var runs []env.ObservedRun
	var more bool
	err := env.Read(ctx, path, func(db *sql.DB) error {
		var err error
		runs, more, err = env.SelectRuns(ctx, db, "unit", sel, from, until, limit)
		return err
	})
	return runs, more, err
}

func TestSelectRunsMemberClocks(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	from := f.now.In(time.FixedZone("local", 8*3600))
	until := from.Add(time.Minute)
	d := f.device
	d.Site = "west"
	a := historyFixture(d, from, "a", "first", "cpu")
	a.Finished = until.Add(time.Hour)
	b := historyFixture(d, from.Add(time.Nanosecond), "b", "second", "cpu")
	c := historyFixture(d, until, "c", "excluded", "cpu")
	other := historyFixture(d, from, "other", "other", "cpu")
	other.Module = "other"
	// One dimension reports its oldest command, outside the requested window.
	multi := historyFixture(d, from.Add(-time.Second), "multi", "old", "cpu")
	edge := historyFixture(d, until.Add(-time.Nanosecond), "edge", "new", "cpu")
	m := &multi.Devices[0]
	m.Capture.Outputs = append(m.Capture.Outputs, edge.Devices[0].Capture.Outputs...)
	dim := &m.Receipt.Dimensions[0]
	dim.Commands = append(dim.Commands, edge.Devices[0].Receipt.Dimensions[0].Commands...)
	dim.Status = evidence.StatusPartial
	multi.Finished = until
	sibling := d
	sibling.ID = "sibling"
	multi.Devices = append(multi.Devices, historyFixture(sibling, from, "sib", "sib", "cpu").Devices...)
	for _, run := range []env.Collection{a, b, c, other, multi} {
		f.save(t, run)
	}
	d.Site = "east"
	f.save(t, historyFixture(d, until.Add(2*time.Hour), "changed", "moved", "cpu"))
	sel, err := device.ParseSelection([]string{"site=west"}, []string{"id=sibling"})
	if err != nil {
		t.Fatal(err)
	}
	runs, more, err := windowRuns(t.Context(), f.path, sel, from, until, 3)
	if err != nil || more || len(runs) != 3 || runs[0].ID != "multi" || runs[1].ID != "b" || runs[2].ID != "a" {
		t.Fatalf("runs=%+v more=%v err=%v", runs, more, err)
	}
	if !runs[0].FirstObservedAt.Equal(edge.Started) || !runs[0].ObservedAt.Equal(edge.Started) || !runs[2].Finished.Equal(a.Finished) {
		t.Fatalf("wrong clocks: %+v", runs)
	}
	runs, more, err = windowRuns(t.Context(), f.path, device.Selector{}, from, until, 1)
	if err != nil || !more || len(runs) != 1 || runs[0].ID != "multi" || !runs[0].FirstObservedAt.Equal(from) {
		t.Fatalf("limited runs=%+v more=%v err=%v", runs, more, err)
	}
}

func TestSelectRunsFailedAndInherited(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	at := f.now
	fail := func(id string, attempt time.Time) env.Collection {
		r := cache.Receipt{Device: f.device, Failure: failure.CodeIncomplete, Source: cache.SourceUnavailable, LastAttempt: attempt}
		return env.Collection{ID: id, Module: "unit", Started: at, Finished: at.Add(time.Minute), Devices: []env.Member{{Device: f.device, Receipt: r}}}
	}
	f.save(t, fail("legacy", time.Time{}))
	f.save(t, fail("dial", at.Add(time.Second)))
	f.save(t, fail("outside", at.Add(-time.Second)))
	missing := fail("missing", time.Time{})
	missing.Finished = time.Time{}
	f.save(t, missing)
	for _, s := range []cache.Source{cache.SourceReused, cache.SourceFallback} {
		c := historyFixture(f.device, at.Add(2*time.Second), string(s), "old", "cpu")
		c.Started, c.Finished = at.Add(time.Hour), at.Add(time.Hour)
		r := &c.Devices[0].Receipt
		r.Source, r.Dimensions[0].Source, r.Dimensions[0].Commands[0].Source = s, s, s
		f.save(t, c)
	}
	runs, more, err := windowRuns(t.Context(), f.path, device.Selector{}, at, at.Add(2*time.Minute), 10)
	if err != nil || more || len(runs) != 4 {
		t.Fatalf("runs=%+v more=%v err=%v", runs, more, err)
	}
	for i, id := range []string{"reused", "fallback", "dial", "legacy"} {
		if runs[i].ID != id || !runs[i].ObservedAt.IsZero() || !runs[i].FirstObservedAt.IsZero() {
			t.Fatalf("wrong result for %s: %+v", id, runs[i])
		}
	}
	runs, more, err = windowRuns(t.Context(), f.path, device.Selector{}, at.Add(time.Hour), at.Add(2*time.Hour), 10)
	if err != nil || more || len(runs) != 0 {
		t.Fatalf("publication refreshed an old observation: %+v, %v", runs, err)
	}
}

func TestSelectRunsValidation(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	at := f.now
	for _, tc := range []struct {
		name        string
		from, until time.Time
		limit       int
	}{
		{"missing", time.Time{}, at, 1}, {"reversed", at.Add(time.Second), at, 1}, {"empty", at, at, 1},
		{"zero limit", at, at.Add(time.Minute), 0}, {"oversize", at, at.Add(time.Minute), 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := windowRuns(t.Context(), f.path, device.Selector{}, tc.from, tc.until, tc.limit); err == nil {
				t.Fatal("invalid query accepted")
			}
		})
	}
}

func TestSelectRunsIntegrity(t *testing.T) {
	t.Parallel()
	f := newRotationFixture(t)
	ctx, at := t.Context(), f.now
	f.save(t, historyFixture(f.device, at, "run", "bytes", "cpu"))
	read := func(path string) error {
		_, _, err := windowRuns(ctx, path, device.Selector{}, at, at.Add(time.Minute), 1)
		return err
	}
	public := filepath.Join(t.TempDir(), "public.sqlite")
	if err := env.Export(ctx, f.path, public, false); err != nil {
		t.Fatal(err)
	}
	if err := read(public); !errors.Is(err, env.ErrReplayUnavailable) {
		t.Fatal(err)
	}
	if err := f.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DROP INDEX collections_newest")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := read(f.path); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE private_members SET device_json=json_set(device_json,'$.site','other')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sel, err := device.ParseSelector("site=west")
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := windowRuns(ctx, f.path, sel, at, at.Add(time.Minute), 1)
	if !slices.Contains(failure.Classify(err), failure.CodeStorage) || len(got) > 0 {
		t.Fatalf("unverified receipt: %v, %v", got, err)
	}
}
