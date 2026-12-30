package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
)

// BatchSummary is public metadata about an immutable run. Failure counts
// include selected devices with no usable acquisition.
type BatchSummary struct {
	ID       string `json:"collection_id"`
	Started  string `json:"started_at"`
	Finished string `json:"finished_at"`
	Members  int    `json:"members"`
	Failed   int    `json:"failed"`
}

// MemberSummary excludes credentials, labels, command text and bodies.
type MemberSummary struct {
	Key          string       `json:"device_key"`
	DeviceID     string       `json:"device_id"`
	Platform     string       `json:"platform"`
	Source       cache.Source `json:"source"`
	Failure      failure.Code `json:"failure,omitempty"`
	Observations int          `json:"observations"`
}

// IdentityConflict flags members whose device identity cannot support a
// public model. A failure of one command may still leave other tables usable.
func (m MemberSummary) IdentityConflict() bool {
	return m.Failure == failure.CodeDrifted
}

func privateScope(ctx context.Context, db *sql.DB, ref CollectionRef) error {
	if err := checkPrivate(ctx, db, ref.Environment); err != nil {
		return err
	}
	if ref.Module == "" {
		return ErrReplayUnavailable
	}
	if ref.ID == "" {
		return nil
	}
	var ok bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM collections WHERE module=? AND collection_id=?)", ref.Module, ref.ID).Scan(&ok); err != nil {
		return fmt.Errorf("environment: verify scope: %w", err)
	}
	if !ok {
		return ErrReplayUnavailable
	}
	return nil
}

// ListBatches returns runs newest first, strictly after the optional cursor
// ref.ID in that ordering. Later commits cannot shift a page offset.
func ListBatches(ctx context.Context, path string, ref CollectionRef, limit int) ([]BatchSummary, error) {
	if limit < 1 || limit > 101 {
		return nil, errors.New("environment: invalid batch limit")
	}
	return listBatches(ctx, path, ref, limit, nil, nil)
}

// DescribeBatch returns a single pinned run with authenticated member headers,
// without reading raw command bodies or consulting the latest projection.
func DescribeBatch(ctx context.Context, path string, ref CollectionRef) (BatchSummary, error) {
	if ref.ID == "" {
		return BatchSummary{}, ErrReplayUnavailable
	}
	page := []BatchSummary{{ID: ref.ID}}
	err := Read(ctx, path, func(db *sql.DB) error {
		if err := privateScope(ctx, db, ref); err != nil {
			return err
		}
		b := &page[0]
		if err := db.QueryRowContext(ctx, "SELECT started_at,finished_at FROM collections WHERE module=? AND collection_id=?", ref.Module, ref.ID).Scan(&b.Started, &b.Finished); err != nil {
			return fmt.Errorf("environment: describe batch: %w", err)
		}
		return countMembers(ctx, db, page, nil, nil)
	})
	if err != nil {
		return BatchSummary{}, err
	}
	return page[0], nil
}

// ListMembers uses historical inventory for the selected run. Never join
// current device fields onto an older acquisition.
func ListMembers(ctx context.Context, path string, ref CollectionRef, offset, limit int) ([]MemberSummary, error) {
	if ref.ID == "" || offset < 0 || limit < 1 || limit > 101 {
		return nil, errors.New("environment: invalid member page")
	}
	out := make([]MemberSummary, 0, limit)
	err := Read(ctx, path, func(db *sql.DB) error {
		if err := privateScope(ctx, db, ref); err != nil {
			return err
		}
		const query = `SELECT m.device_key,` + headerColumns + `,
   (SELECT count(*) FROM observations o WHERE o.collection_id=m.collection_id AND o.device_key=m.device_key)
   FROM members m LEFT JOIN private_members p USING(collection_id,device_key)
   WHERE m.collection_id=? ORDER BY m.device_key LIMIT ? OFFSET ?`
		rows, err := db.QueryContext(ctx, query, ref.ID, limit, offset)
		if err != nil {
			return fmt.Errorf("environment: list members: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var m MemberSummary
			var h memberHeader
			fields := append([]any{&m.Key}, h.columns()...)
			if err := rows.Scan(append(fields, &m.Observations)...); err != nil {
				return fmt.Errorf("environment: read member: %w", err)
			}
			d, src, code, err := h.summary(ref.ID, m.Key)
			if err != nil {
				return err
			}
			m.DeviceID, m.Platform, m.Source, m.Failure = d.ID, d.Platform, src, code
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Legacy collectors could publish a conflicting command without setting a
// member failure. Derive the directory status without changing pinned history.
func (h *memberHeader) summary(id, key string) (device.Device, cache.Source, failure.Code, error) {
	m, err := h.verify(id, key)
	if err != nil {
		return device.Device{}, "", "", err
	}
	if m.Receipt.Failure != "" && !m.Receipt.Failure.Valid() {
		return device.Device{}, "", "", integrityError("invalid_failure")
	}
	if m.Receipt.IdentityConflict() {
		return m.Device, cache.SourceUnavailable, failure.CodeDrifted, nil
	}
	src := m.Receipt.Source
	if !src.Available() {
		src = cache.SourceUnavailable
	}
	return m.Device, src, m.Receipt.Failure, nil
}

// VerifiedMember contains command receipts aligned with the private outputs.
// Consume the pair as read-only data for the lifetime of one projection.
type VerifiedMember struct {
	Member
	Proofs []cache.CommandReceipt
}

// PinnedMember verifies the environment, producer, batch and device in the
// same generation. A missing member never falls back to a prior success.
func PinnedMember(ctx context.Context, path string, ref CollectionRef, key string) (VerifiedMember, error) {
	if ref.ID == "" || key == "" {
		return VerifiedMember{}, ErrReplayUnavailable
	}
	var m VerifiedMember
	err := Read(ctx, path, func(db *sql.DB) error {
		var err error
		m, err = PinnedMemberInView(ctx, db, ref, key)
		return err
	})
	if err != nil {
		return VerifiedMember{}, err
	}
	return m, nil
}

// PinnedMemberInView reads one verified member inside an existing Read callback.
// The caller must discard all results if the outer generation check fails.
func PinnedMemberInView(ctx context.Context, db *sql.DB, ref CollectionRef, key string) (VerifiedMember, error) {
	if ref.ID == "" || key == "" {
		return VerifiedMember{}, ErrReplayUnavailable
	}
	if err := privateScope(ctx, db, ref); err != nil {
		return VerifiedMember{}, err
	}
	m, err := loadVerifiedMember(ctx, db, ref.ID, key)
	if errors.Is(err, sql.ErrNoRows) {
		return VerifiedMember{}, ErrReplayUnavailable
	}
	return m, err
}

// ListScopedBatches counts only authorized historical members, before applying
// the page limit. A cursor must refer to a batch visible to the same filter.
// The query never reads command bodies or joins against today's inventory.
func ListScopedBatches(ctx context.Context, path string, ref CollectionRef, limit int, allow func(device.Device) bool) ([]BatchSummary, error) {
	if allow == nil || limit < 1 || limit > 101 {
		return nil, ErrReplayUnavailable
	}
	return listBatches(ctx, path, ref, limit, allow, nil)
}

func checkBatchCursor(ctx context.Context, db *sql.DB, ref CollectionRef, allow func(device.Device) bool) error {
	if err := privateScope(ctx, db, ref); err != nil {
		return err
	}
	if ref.ID == "" || allow == nil {
		return nil
	}
	cursor := []BatchSummary{{ID: ref.ID}}
	if err := countMembers(ctx, db, cursor, allow, nil); err != nil {
		return err
	}
	if cursor[0].Members == 0 {
		return ErrReplayUnavailable
	}
	return nil
}

// ListScopedRosters returns only authorized member keys for comparing the
// coverage of successive acquisitions without loading command bodies.
// The roster and its summary are derived from the same verified headers.
func ListScopedRosters(ctx context.Context, path string, ref CollectionRef, limit int, allow func(device.Device) bool) ([]BatchSummary, map[string][]string, error) {
	if allow == nil || limit < 1 || limit > 101 {
		return nil, nil, ErrReplayUnavailable
	}
	keys := map[string][]string{}
	page, err := listBatches(ctx, path, ref, limit, allow, keys)
	if err != nil {
		return nil, nil, err
	}
	out := make(map[string][]string, len(page))
	for _, b := range page {
		out[b.ID] = keys[b.ID]
	}
	return page, out, nil
}

func listBatches(ctx context.Context, path string, ref CollectionRef, limit int, allow func(device.Device) bool, keys map[string][]string) ([]BatchSummary, error) {
	out := make([]BatchSummary, 0, limit)
	err := Read(ctx, path, func(db *sql.DB) error {
		if err := checkBatchCursor(ctx, db, ref, allow); err != nil {
			return err
		}
		pageSize := limit
		for {
			page, err := batchPage(ctx, db, ref, pageSize)
			if err != nil || len(page) == 0 {
				return err
			}
			if err := countMembers(ctx, db, page, allow, keys); err != nil {
				return err
			}
			for _, row := range page {
				if allow == nil || row.Members > 0 {
					out = append(out, row)
					if len(out) == limit {
						return nil
					}
				}
			}
			if len(page) < pageSize {
				return nil
			}
			ref.ID = page[len(page)-1].ID
			// Amortize cursor queries when most batches are outside the scope.
			pageSize = min(101, pageSize*2)
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Sort only the small batch metadata. Read each page's verified headers
// in one streaming query, never sorting private receipts or fetching bodies.
func batchPage(ctx context.Context, db *sql.DB, ref CollectionRef, limit int) ([]BatchSummary, error) {
	rows, err := db.QueryContext(ctx, `SELECT collection_id,started_at,finished_at
 FROM collections WHERE module=? AND (?='' OR
 (coalesce(nullif(finished_at,''),started_at),collection_id) <
 (SELECT coalesce(nullif(finished_at,''),started_at),collection_id FROM collections WHERE collection_id=?))
 ORDER BY coalesce(nullif(finished_at,''),started_at) DESC,collection_id DESC LIMIT ?`, ref.Module, ref.ID, ref.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("environment: list batches: %w", err)
	}
	defer rows.Close()
	page := make([]BatchSummary, 0, limit)
	for rows.Next() {
		var row BatchSummary
		if err := rows.Scan(&row.ID, &row.Started, &row.Finished); err != nil {
			return nil, err
		}
		page = append(page, row)
	}
	return page, rows.Err()
}

func countMembers(ctx context.Context, db *sql.DB, page []BatchSummary, allow func(device.Device) bool, keys map[string][]string) error {
	ids := make([]string, len(page))
	for i := range page {
		ids[i] = page[i].ID
	}
	arg, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	const query = `SELECT j.key,m.device_key,` + headerColumns + `
 FROM json_each(?) j CROSS JOIN members m ON m.collection_id=j.value
 LEFT JOIN private_members p USING(collection_id,device_key)`
	rows, err := db.QueryContext(ctx, query, string(arg))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var index int
		var key string
		var h memberHeader
		if err := rows.Scan(append([]any{&index, &key}, h.columns()...)...); err != nil {
			return err
		}
		b := &page[index]
		d, _, code, err := h.summary(b.ID, key)
		if err != nil {
			return err
		}
		if allow != nil && !allow(d) {
			continue
		}
		if keys != nil {
			keys[b.ID] = append(keys[b.ID], key)
		}
		b.Members++
		if code != "" {
			b.Failed++
		}
	}
	return rows.Err()
}
