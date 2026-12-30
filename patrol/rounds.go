package patrol

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/store/disk"
	"github.com/gatework/netops/v2/store/environment"
)

// Each task has its own bounded, atomic receipt file. It is not a hold.
type journal struct {
	Version int     `json:"version"`
	Entries []Round `json:"entries"`
	Digest  string  `json:"digest"`
}

func checksum(a []Round) string {
	data, _ := json.Marshal(a)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func roundPath(dir, job string) string { return filepath.Join(dir, job+".patrol-v1.json") }

func rounds(ctx context.Context, dir, env, job string) ([]Round, error) {
	path := roundPath(dir, job)
	if err := bootstrap.CheckManagedPath(dir, path); err != nil {
		return nil, err
	}
	data, _, err := disk.ReadFile(ctx, path, 1<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var log journal
	if json.Unmarshal(data, &log) != nil || log.Version != 1 || len(log.Entries) > 32 || log.Digest != checksum(log.Entries) {
		return nil, disk.ErrUnsafe
	}
	for _, e := range log.Entries {
		if e.Job != job || e.Environment != env || e.Scope == "" || e.At.IsZero() {
			return nil, disk.ErrUnsafe
		}
	}
	return log.Entries, nil
}

// Record is called by the single scheduler while holding its publication slot.
// Replace the reservation on completion. Interrupted attempts remain visible.
func Record(ctx context.Context, dir string, r Round) error {
	if !filepath.IsLocal(r.Job) || filepath.Base(r.Job) != r.Job || r.Environment == "" || r.Scope == "" || r.At.IsZero() {
		return disk.ErrUnsafe
	}
	entries, err := rounds(ctx, dir, r.Environment, r.Job)
	if err != nil {
		return err
	}
	if len(entries) > 0 && entries[0].At.Equal(r.At) && entries[0].Scope == r.Scope {
		entries = entries[1:]
	}
	entries = append([]Round{r}, entries[:min(len(entries), 31)]...)
	b, err := json.Marshal(journal{1, entries, checksum(entries)})
	if err != nil {
		return err
	}
	_, err = disk.WriteFile(ctx, roundPath(dir, r.Job), b)
	return err
}

func (r *Round) id(module string) string {
	switch module {
	case "swtele":
		return r.Ledger
	case "firemon":
		return r.Snapshot
	}
	return r.Collection
}

// Confirm binds actual membership and dimensions after the producer commits.
// A reused command cannot advance the observed clock of a regular inspection.
func (r *Round) Confirm(ctx context.Context, path string) error {
	module, _, _ := strings.Cut(r.Job, ".")
	if r.id(module) == "" || r.Collection == "" {
		return environment.ErrReplayUnavailable
	}
	ctx = environment.WithPrivateEnvironment(ctx, r.Environment)
	return environment.Read(ctx, path, func(db *sql.DB) error {
		rows, err := db.QueryContext(ctx, `SELECT m.device_key,m.source,m.failure,v.dimension,v.status,v.source,v.observed_at
 FROM v1_collections c JOIN v1_members m USING(collection_id) LEFT JOIN v1_coverage v USING(collection_id,device_key)
 WHERE c.module=? AND c.collection_id=? ORDER BY m.device_key,v.dimension`, module, r.Collection)
		if err != nil {
			return err
		}
		defer rows.Close()
		var last string
		h := sha256.New()
		r.Members = 0
		r.Dimensions = nil
		for rows.Next() {
			var k, source, failure string
			var dim, state, origin, stamp sql.NullString
			if err := rows.Scan(&k, &source, &failure, &dim, &state, &origin, &stamp); err != nil {
				return err
			}
			if k != last {
				r.Members++
				last = k
			}
			fmt.Fprintf(h, "%s\x00%s\n", k, dim.String)
			if !slices.Contains(r.Dimensions, dim.String) {
				r.Dimensions = append(r.Dimensions, dim.String)
			}
			at, e := time.Parse(time.RFC3339Nano, stamp.String)
			if e != nil || state.String != "complete" || failure != "" || at.After(r.Finished) {
				r.State = "incomplete"
			} else if (source != "collected" || origin.String != "collected" || at.Before(r.At)) && r.State == "completed" {
				r.State = "reused"
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if r.Members == 0 {
			return environment.ErrReplayUnavailable
		}
		r.Coverage = fmt.Sprintf("%x", h.Sum(nil))
		return nil
	})
}

type scheduleKey struct{}

// WithFullSchedule permits comparing module-level receipts after an explicit
// whole-environment grant. A device filter alone cannot reveal fleet history.
func WithFullSchedule(ctx context.Context, module string) context.Context {
	return context.WithValue(ctx, scheduleKey{}, module)
}
func scheduled(ctx context.Context, q Query) (Query, []string) {
	if operator.DeviceAuthorization(ctx) != nil && ctx.Value(scheduleKey{}) != q.Module || q.Module == "bam" || !q.Layout.Managed() {
		return q, nil
	}
	l := q.Layout
	l.App = "netops"
	paths := l.Paths(q.Environment)
	if paths.Dir == "" {
		return q, nil
	}
	if err := bootstrap.CheckManagedPath(paths.Dir, paths.Jobs()); err != nil {
		return q, []string{"invalid_receipt"}
	}
	var gaps []string
	var chosen Query
	var scope string
	var project, local bootstrap.SchedulePeriods
	if q.Profile != nil {
		project = q.Profile.Schedule().SchedulePeriods
		if m := q.Profile.Collect.Modules[q.Module].Schedule; m != nil {
			local = m.SchedulePeriods
			if m.All || len(m.Select) > 0 {
				scope = string(ScheduleScope(q.Environment, q.Module, m))
			}
		}
	}
	for _, class := range classes(q.Module, local, project) {
		job := q.Module + "." + class
		entries, err := rounds(ctx, paths.Jobs(), q.Environment, job)
		if err != nil {
			gaps = append(gaps, "invalid_receipt")
			continue
		}
		if len(entries) == 0 {
			continue
		}
		if scope != "" && entries[0].Scope != scope {
			gaps = append(gaps, "scope_changed")
			continue
		}
		if entries[0].State != "completed" || entries[0].Finished.After(q.Now) {
			gaps = append(gaps, "last_round_incomplete", "incomplete_"+class)
		}
		if chosen.Scheduled {
			continue
		}
		pair, missing := selectPair(ctx, q, entries)
		gaps = append(gaps, missing...)
		if pair.Scheduled {
			chosen = pair
		}
	}
	if chosen.Scheduled {
		return chosen, gaps
	}
	return q, gaps
}

// ScheduleScope identifies a target set independently of ordering or retiming.
func ScheduleScope(environment, module string, local *bootstrap.ModuleSchedule) evidence.Digest {
	clauses := make([]string, 0, len(local.Select))
	for _, expr := range local.Select {
		terms := strings.FieldsFunc(expr, func(r rune) bool { return strings.ContainsRune(", \t\n\r", r) })
		slices.Sort(terms)
		clauses = append(clauses, strings.Join(slices.Compact(terms), ","))
	}
	return evidence.NewHasher("schedule-scope-v1").
		String("environment", environment).String("module", module).
		Bool("all", local.All).Set("select", clauses).Sum()
}

func classes(module string, local, project bootstrap.SchedulePeriods) []string {
	var out []string
	add := func(name string, a, b *time.Duration) {
		if a == nil {
			a = b
		}
		if a == nil || *a > 0 {
			out = append(out, name)
		}
	}
	if module != "baseline" && module != "firemon" {
		add("runtime", local.Runtime, project.Runtime)
		add("fast", local.Fast, project.Fast)
	}
	add("running_config", local.RunningConfig, project.RunningConfig)
	return out
}

// LastReceipt is the most recent regular attempt for this declared selection.
func LastReceipt(ctx context.Context, dir, env, job string, scope evidence.Digest) (*Round, error) {
	rows, err := rounds(ctx, dir, env, job)
	if err != nil || len(rows) == 0 || rows[0].Scope != string(scope) {
		return nil, err
	}
	return &rows[0], nil
}

func selectPair(ctx context.Context, q Query, entries []Round) (Query, []string) {
	var pair []Round
	var gaps []string
	for _, r := range entries {
		if r.Scope != entries[0].Scope {
			gaps = append(gaps, "scope_changed")
			break
		}
		if r.State != "completed" || r.Finished.After(q.Now) {
			continue
		}
		id := r.id(q.Module)
		if id == "" || r.Coverage == "" || r.Finished.Before(r.At) || len(pair) > 0 && (!r.Finished.Before(pair[0].At) || pair[0].id(q.Module) == id) {
			continue
		}
		if len(pair) > 0 && pair[0].Coverage != r.Coverage {
			gaps = append(gaps, "scope_changed")
			break
		}
		saved := r.Coverage
		if r.Confirm(ctx, q.Path) != nil || r.State != "completed" || saved != r.Coverage {
			gaps = append(gaps, "round_unavailable")
			break
		}
		pair = append(pair, r)
		if len(pair) == 2 {
			q.AfterRound, q.BeforeRound = pair[0], pair[1]
			q.After, q.Before = pair[0].id(q.Module), pair[1].id(q.Module)
			q.Scheduled = true
			break
		}
	}
	return q, gaps
}
