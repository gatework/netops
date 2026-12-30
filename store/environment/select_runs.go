package environment

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
)

// ObservedRun retains the original batch times. Its observation interval covers
// successful live commands of matching members inside the requested window.
// Zero bounds indicate that the selection has no such observation.
type ObservedRun struct {
	Run
	FirstObservedAt time.Time `json:"first_observed_at,omitzero"`
	ObservedAt      time.Time `json:"observed_at,omitzero"`
}

// Bound private receipt verification and sort only keys in SQLite. Do not
// constrain successful observations by publication time: late imports and
// inherited answers can have very different publication and sample clocks.
const maxWindowMembers = 8192

const windowMembers = `WITH candidates AS MATERIALIZED (
 SELECT c.collection_id,m.device_key,c.started_at,c.finished_at
 FROM collections c CROSS JOIN members m ON m.collection_id=c.collection_id
 WHERE c.module=?1 AND (
 EXISTS (SELECT 1 FROM observations o WHERE o.collection_id=m.collection_id AND o.device_key=m.device_key
   AND o.observed_at>=?2 AND o.observed_at<?3)
 OR ((m.failure<>'' OR EXISTS (SELECT 1 FROM coverage v WHERE v.collection_id=m.collection_id
   AND v.device_key=m.device_key AND v.status='failed'))
   AND (c.finished_at='' OR c.finished_at>=?2) AND c.started_at<?3))
 ORDER BY coalesce(nullif(c.finished_at,''),c.started_at) DESC,c.collection_id DESC,m.device_key
 LIMIT ?4)
 SELECT w.collection_id,w.device_key,w.started_at,w.finished_at,` + headerColumns + `
 FROM candidates w JOIN members m USING(collection_id,device_key)
 LEFT JOIN private_members p USING(collection_id,device_key)`

type windowRun struct {
	ObservedRun
	latest time.Time
}

// SelectRuns finds whole private batches for one module in [from, until)
// inside a Read callback. Newest matching original clocks come first, then
// descending collection ID. The limit is 1..100. A true second result means
// there are more runs or the member scan was incomplete. Never infer absence
// or uniqueness from a truncated selection.
//
// This is a candidate directory. A match can be a failed attempt or an
// inherited command at its original time. Replay by ID and check the target,
// command proofs and individual times before drawing any conclusion.
func SelectRuns(ctx context.Context, db *sql.DB, module string, sel device.Selector, from, until time.Time, limit int) ([]ObservedRun, bool, error) {
	if !validName.MatchString(module) || from.IsZero() || until.IsZero() || !from.Before(until) || limit < 1 || limit > 100 {
		return nil, false, errors.New("environment: invalid observation window or limit")
	}
	var private bool
	if err := db.QueryRowContext(ctx, "SELECT count(*)=1 AND min(private)=1 FROM metadata").Scan(&private); err != nil {
		return nil, false, err
	}
	if !private {
		return nil, false, ErrReplayUnavailable
	}
	rows, err := db.QueryContext(ctx, windowMembers, module, utc(from), utc(until), maxWindowMembers+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	selected := make(map[string]*windowRun)
	count := 0
	for rows.Next() {
		count++
		if count > maxWindowMembers {
			// Do not expose a partial interval for a batch split by the cap.
			return nil, true, ctx.Err()
		}
		run, m, err := scanWindowMember(rows, module)
		if err != nil {
			return nil, false, err
		}
		if !sel.Match(m.Device) {
			continue
		}
		r := selected[run.ID]
		if r == nil {
			r = &windowRun{Run: run}
		}
		r.observe(&m.Receipt, from, until)
		if !r.latest.IsZero() {
			selected[run.ID] = r
		}
	}
	if err := errors.Join(rows.Err(), ctx.Err()); err != nil {
		return nil, false, err
	}
	ranked := slices.SortedFunc(maps.Values(selected), func(a, b *windowRun) int {
		return cmp.Or(b.latest.Compare(a.latest), cmp.Compare(b.ID, a.ID))
	})
	out := make([]ObservedRun, min(len(ranked), limit))
	for i := range out {
		out[i] = ranked[i].ObservedRun
	}
	return out, len(ranked) > limit, nil
}

func scanWindowMember(rows *sql.Rows, module string) (Run, Member, error) {
	var h memberHeader
	var key, start, end string
	run := Run{Module: module}
	if err := rows.Scan(append([]any{&run.ID, &key, &start, &end}, h.columns()...)...); err != nil {
		return Run{}, Member{}, err
	}
	var err error
	if start != "" {
		run.Started, err = time.Parse(time.RFC3339Nano, start)
	}
	if err == nil && end != "" {
		run.Finished, err = time.Parse(time.RFC3339Nano, end)
	}
	if err != nil || !run.Finished.IsZero() && run.Started.After(run.Finished) {
		return Run{}, Member{}, integrityError("invalid_collection_time")
	}
	m, err := h.verify(run.ID, key)
	return run, m, err
}

func (r *windowRun) observe(receipt *cache.Receipt, from, until time.Time) {
	inWindow := func(at time.Time) bool { return !at.IsZero() && !at.Before(from) && at.Before(until) }
	conflict := receipt.IdentityConflict()
	failed := receipt.Failure != ""
	hasOutput := false
	for _, dim := range receipt.Dimensions {
		failed = failed || dim.Status == evidence.StatusFailed
		for _, cmd := range dim.Commands {
			if !cmd.Source.Available() || cmd.ObservedAt.IsZero() || !cmd.Digest.Valid() {
				continue
			}
			hasOutput = true
			at := cmd.ObservedAt.UTC()
			if !inWindow(at) {
				continue
			}
			if at.After(r.latest) {
				r.latest = at
			}
			if conflict || cmd.Source != cache.SourceCollected || cmd.Failure != "" {
				continue
			}
			r.include(at)
		}
	}
	// A failed dial can have no command clock. Older receipts also lack
	// LastAttempt: keep only a failure wholly contained in the window.
	if failed && !hasOutput {
		at := receipt.LastAttempt
		if at.IsZero() && inWindow(r.Started) && inWindow(r.Finished) {
			at = r.Started
		}
		if inWindow(at) && at.After(r.latest) {
			r.latest = at
		}
	}
}

func (r *windowRun) include(at time.Time) {
	if r.FirstObservedAt.IsZero() || at.Before(r.FirstObservedAt) {
		r.FirstObservedAt = at
	}
	if at.After(r.ObservedAt) {
		r.ObservedAt = at
	}
}
