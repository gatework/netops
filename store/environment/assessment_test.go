package environment_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/device"
	env "github.com/gatework/netops/v2/store/environment"
)

// Use one physical command per member. Some rules have no observation, so
// repeats must match both nullable and non-nullable observation references.
func assessmentRows(tb testing.TB, db *env.DB, id string, devices, rules int) []env.Finding {
	tb.Helper()
	at := time.Unix(1_700_000_000, 0)
	c := env.Collection{ID: id, Module: "unit", Started: at, Finished: at}
	rows := make([]env.Finding, 0, devices*rules)
	ip := netip.MustParseAddr("2001:db8::1")
	for i := range devices {
		d := device.Device{ID: fmt.Sprintf("edge-%d", i), Mgmt: ip}
		ip = ip.Next()
		m := historyFixture(d, at, id, "sample", "cpu").Devices[0]
		c.Devices = append(c.Devices, m)
		key := m.Receipt.DeviceKey()
		for j := range rules {
			f := env.Finding{DeviceKey: key, Rule: fmt.Sprintf("check.%d", j), Status: "pass", Severity: "high"}
			if j%3 != 0 {
				f.ObservationID = env.ObservationID(id, key, 0)
			}
			rows = append(rows, f)
		}
	}
	if err := db.Save(tb.Context(), c); err != nil {
		tb.Fatal(err)
	}
	return rows
}

func TestAssessmentIndexMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	initial := assessmentRows(t, db, "saved", 2, 3)
	if err = db.RecordAssessment(ctx, "saved", initial); err != nil {
		t.Fatal(err)
	}
	// Simulate an old store, including a historical duplicate with a NULL.
	if err = db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS findings_lookup;
		 INSERT INTO findings SELECT * FROM findings WHERE observation_id IS NULL LIMIT 1`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	assertState := func(indexed bool, count int) {
		t.Helper()
		err := env.Read(ctx, path, func(r *sql.DB) error {
			var has bool
			var n int
			if err := r.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='findings_lookup' AND type='index'),count(*) FROM v1_findings`).Scan(&has, &n); err != nil {
				return err
			}
			if has != indexed || count != n {
				t.Fatalf("index=%t count=%d, want %t/%d", has, n, indexed, count)
			}
			if !indexed {
				return nil
			}
			rs, err := r.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT 1 FROM findings WHERE collection_id=? AND device_key=? AND observation_id IS nullif(?,'') AND rule=? AND severity=? AND status=?`, "saved", initial[0].DeviceKey, "", initial[0].Rule, "high", "pass")
			if err != nil {
				return err
			}
			defer rs.Close()
			var seen bool
			for rs.Next() {
				var node, parent, unused int
				var plan string
				if err := rs.Scan(&node, &parent, &unused, &plan); err != nil {
					return err
				}
				t.Log(plan)
				seen = seen || strings.Contains(plan, "SEARCH findings USING COVERING INDEX findings_lookup")
			}
			if err := rs.Err(); err != nil {
				return err
			}
			if !seen {
				t.Error("missing covering assessment index")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	assertState(false, 7)
	db, err = env.OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	assertState(true, 7)
	if err = db.RecordAssessment(ctx, "saved", initial); err != nil {
		t.Fatal(err)
	}
	assertState(true, 7)
	other := initial[0]
	other.Status = "fail"
	if err = db.RecordAssessment(ctx, "saved", []env.Finding{other, {}}); err == nil {
		t.Fatal("invalid row accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err = db.RecordAssessment(cancelled, "saved", []env.Finding{other}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertState(true, 7)
	if err = db.RecordAssessment(ctx, "saved", []env.Finding{other, other}); err != nil {
		t.Fatal(err)
	}
	assertState(true, 8)
}

func BenchmarkRecordAssessment(b *testing.B) {
	for _, rules := range []int{1, 8, 55} {
		b.Run(fmt.Sprintf("rows=%d", 1000*rules), func(b *testing.B) {
			ctx := b.Context()
			db, err := env.OpenWriter(ctx, filepath.Join(b.TempDir(), "lab.sqlite"), "lab")
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			rows := assessmentRows(b, db, "current", 1000, rules)
			b.ReportAllocs()
			for b.Loop() {
				if err := db.RecordAssessment(ctx, "current", rows); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				if err := db.Write(ctx, func(tx *sql.Tx) error {
					r, err := tx.ExecContext(ctx, "DELETE FROM findings WHERE collection_id='current'")
					if err != nil {
						return err
					}
					n, err := r.RowsAffected()
					if n != int64(len(rows)) {
						b.Fatalf("persisted %d/%d rows", n, len(rows))
					}
					return err
				}); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}
