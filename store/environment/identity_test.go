package environment

import (
	"context"
	"database/sql"
	"fmt"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

type countingReader struct {
	*sql.DB
	queries int
}

func (r *countingReader) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	r.queries++
	return r.DB.QueryContext(ctx, query, args...)
}

func (r *countingReader) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	r.queries++
	return r.DB.QueryRowContext(ctx, query, args...)
}

func TestCurrentBatchesReceiptReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "lab.sqlite")
	db, err := OpenWriter(ctx, path, "lab")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	c := Collection{ID: "batch", Module: "unit", Started: now, Finished: now}
	var states []DimensionState
	for i := range 1000 {
		d := device.Device{ID: fmt.Sprintf("switch-%d", i), Mgmt: netip.AddrFrom4([4]byte{192, 0, byte(i / 250), byte(i%250 + 1)})}
		r := cache.Receipt{Device: d, Source: cache.SourceUnavailable, Failure: failure.CodeIncomplete}
		if i == 999 {
			r.Failure = failure.CodeDrifted
		}
		for _, dim := range []evidence.Dimension{"cpu", "memory"} {
			r.Dimensions = append(r.Dimensions, cache.DimensionReceipt{Dimension: dim, Status: evidence.StatusFailed, Source: cache.SourceUnavailable})
			states = append(states, DimensionState{DeviceKey: r.DeviceKey(), Dimension: dim, AttemptID: c.ID, Status: evidence.StatusFailed})
		}
		c.Devices = append(c.Devices, Member{Device: d, Receipt: r})
	}
	if err := db.Save(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := Read(WithPrivateEnvironment(ctx, "lab"), path, func(conn *sql.DB) error {
		counted := &countingReader{DB: conn}
		if err := verifyCurrentIdentities(ctx, counted, c.Module, states); err != nil {
			return err
		}
		if counted.queries > 4 || states[len(states)-1].MemberFailure != failure.CodeDrifted {
			t.Errorf("queries=%d last=%+v", counted.queries, states[len(states)-1])
		}
		_, err := ReadIdentityConflicts(ctx, conn, []MemberRef{{CollectionID: "missing", DeviceKey: states[0].DeviceKey}})
		if err == nil {
			t.Error("accepted missing private header")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
