package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/governance"
	"github.com/gatework/netops/v2/store"
)

func validApproval(a governance.Approval) bool {
	return a.By != "" && a.By == strings.TrimSpace(a.By) && a.Plan.Valid() && !a.At.IsZero()
}

// Approve records an approval of the exact stored plan. Duplicate approvals
// by the same actor preserve the first decision.
func (j *Journal) Approve(ctx context.Context, planID string, a governance.Approval) error {
	if !validApproval(a) {
		return errors.New("journal: invalid approval")
	}
	body, err := encode(a)
	if err != nil {
		return err
	}
	return j.transact(ctx, func(tx *sql.Tx) error {
		_, plan, err := j.plan(ctx, tx, planID)
		if err != nil {
			return err
		}
		if plan.Digest != a.Plan || a.At.Before(plan.Meta.Created) {
			return errors.New("journal: approval does not match plan")
		}
		checksum := j.approvalDigest(planID, nil, body)
		res, err := tx.ExecContext(ctx, `INSERT INTO approvals VALUES(?,?,?,?,?)
 ON CONFLICT(attempt,plan,actor) DO NOTHING`, j.attempt, planID, a.By, body, checksum)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return j.verifyExisting(ctx, tx, planApprovals+" AND a.actor=?", planID, a.By)
		}
		_, err = j.event(ctx, tx, Event{Kind: "approve", Plan: planID, Digest: a.Plan, Actor: a.By}, a.By, true)
		return err
	})
}

// Approvals returns recorded approvals in commit order.
func (j *Journal) Approvals(ctx context.Context, planID string) ([]governance.Approval, error) {
	rows, err := j.db.QueryContext(ctx, planApprovals+" ORDER BY a.rowid", j.attempt, planID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return j.readApprovals(rows, planID)
}

// ApproveSet records consent for a deployment without saving. Every
// member must be a stored plan. A single-plan set also has its own digest.
func (j *Journal) ApproveSet(ctx context.Context, planIDs []string, a governance.Approval) error {
	return j.approveSet(ctx, planIDs, nil, a)
}

// ApproveSaveSet checks the reviewed plan IDs against their stored envelopes
// and binds the save procedure for each target ID. A plain change-set approval
// cannot authorize persistence. Both variants are read through SetApprovals.
func (j *Journal) ApproveSaveSet(ctx context.Context, planIDs []string, procedures map[string]evidence.Digest, a governance.Approval) error {
	if len(procedures) == 0 || len(procedures) != len(planIDs) {
		return errors.New("journal: invalid save procedure set")
	}
	return j.approveSet(ctx, planIDs, maps.Clone(procedures), a)
}

func (j *Journal) approveSet(ctx context.Context, planIDs []string, procedures map[string]evidence.Digest, a governance.Approval) error {
	if len(planIDs) == 0 || !validApproval(a) {
		return errors.New("journal: invalid change set approval")
	}
	ids := slices.Clone(planIDs)
	slices.Sort(ids)
	var reviewed any = ids
	if procedures != nil {
		reviewed = struct {
			Plans      []string                   `json:"plans"`
			Procedures map[string]evidence.Digest `json:"procedures"`
		}{ids, procedures}
	}
	members, err := encode(reviewed)
	if err != nil {
		return err
	}
	body, err := encode(a)
	if err != nil {
		return err
	}
	return j.transact(ctx, func(tx *sql.Tx) error {
		digests := make([]evidence.Digest, len(ids))
		for i, id := range ids {
			_, plan, err := j.plan(ctx, tx, id)
			if err != nil {
				return err
			}
			if a.At.Before(plan.Meta.Created) {
				return errors.New("journal: approval predates change set")
			}
			digests[i] = plan.Digest
			if procedures != nil {
				target := plan.Target.ID
				digests[i], err = change.SaveMemberDigest(plan.Digest, target, procedures[target])
				if err != nil {
					return err
				}
				delete(procedures, target)
			}
		}
		digest, err := change.SetDigest(digests)
		if err != nil || a.Plan != digest {
			return errors.New("journal: approval does not match change set")
		}
		checksum := j.approvalDigest(string(digest), members, body)
		result, err := tx.ExecContext(ctx, `INSERT INTO set_approvals VALUES(?,?,?,?,?,?)
 ON CONFLICT(attempt,digest,actor) DO NOTHING`, j.attempt, digest, a.By, members, body, checksum)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return j.verifyExisting(ctx, tx, setApprovals+" AND actor=?", string(digest), a.By)
		}
		_, err = j.event(ctx, tx, Event{Kind: "approve_set", Plan: string(digest), Digest: digest, Actor: a.By}, a.By, true)
		return err
	})
}

// SetApprovals returns only the approvals bound to this deployment digest.
func (j *Journal) SetApprovals(ctx context.Context, digest evidence.Digest) ([]governance.Approval, error) {
	rows, err := j.db.QueryContext(ctx, setApprovals+" ORDER BY rowid", j.attempt, digest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return j.readApprovals(rows, string(digest))
}

const planApprovals = `SELECT a.actor,p.digest,NULL,a.body,a.checksum FROM approvals a
 LEFT JOIN plans p USING(attempt,plan) WHERE a.attempt=? AND a.plan=?`

const setApprovals = `SELECT actor,digest,members,body,checksum FROM set_approvals
 WHERE attempt=? AND digest=?`

// Duplicate consent preserves the first decision, provided it is intact.
func (j *Journal) verifyExisting(ctx context.Context, tx *sql.Tx, query, key, actor string) error {
	rows, err := tx.QueryContext(ctx, query, j.attempt, key, actor)
	if err != nil {
		return err
	}
	defer rows.Close()
	_, err = j.readApprovals(rows, key)
	return err
}

func (j *Journal) approvalDigest(key string, members, body []byte) evidence.Digest {
	return evidence.NewHasher("netops/journal/approval/v1").
		String("attempt", j.attempt).String("key", key).
		String("members", string(members)).String("approval", string(body)).Sum()
}

func (j *Journal) readApprovals(rows *sql.Rows, key string) ([]governance.Approval, error) {
	var approvals []governance.Approval
	var total int
	for rows.Next() {
		var actor string
		var digest, checksum evidence.Digest
		var members, body []byte
		if err := rows.Scan(&actor, &digest, &members, &body, &checksum); err != nil {
			return nil, err
		}
		total += len(members) + len(body)
		var a governance.Approval
		if total > store.DefaultLimit || j.approvalDigest(key, members, body) != checksum ||
			json.Unmarshal(body, &a) != nil || !validApproval(a) || a.By != actor || a.Plan != digest {
			return nil, errors.New("journal: invalid stored approval")
		}
		approvals = append(approvals, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(approvals) == 0 {
		return nil, ErrNotFound
	}
	return approvals, nil
}
