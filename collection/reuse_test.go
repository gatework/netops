package collection_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/collection"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/ops"
	"github.com/gatework/netops/v2/store/archive"
)

type blockedDialer struct {
	ops.Dialer
	dials   atomic.Int32
	ready   chan struct{}
	release chan struct{}
}

func (d *blockedDialer) Open(ctx context.Context, member device.Device, read func(context.Context, ops.Session) error) (error, error) {
	if d.dials.Add(1) == 1 {
		close(d.ready)
		select {
		case <-ctx.Done():
			return ctx.Err(), nil
		case <-d.release:
		}
	}
	s := &witnessedSession{configSession: &configSession{}, identity: cache.IdentityMatched}
	s.raw = capture.Capture{Host: member.Mgmt, Outputs: []capture.Output{{Command: "config", Raw: "synthetic", RecordedAt: time.Now().UTC()}}}
	return read(ctx, s), nil
}

func TestReadWithinCoalescesOnlyVerifiedReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dial := &blockedDialer{ready: make(chan struct{}), release: make(chan struct{})}
	c, d, _ := openSource(t, dial, collection.RequireIdentity())
	var wg sync.WaitGroup
	var rows [6]archive.Observation
	var errs [6]error
	for i := range rows {
		wg.Go(func() { rows[i], errs[i] = c.ReadWithin(ctx, d, time.Minute) })
	}
	<-dial.ready
	wait, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.ReadWithin(wait, d, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled waiter: %v", err)
	}
	close(dial.release)
	wg.Wait()
	if dial.dials.Load() != 1 {
		t.Fatalf("dials = %d", dial.dials.Load())
	}
	fresh := 0
	for i, obs := range rows {
		if errs[i] != nil || obs.Proof() == nil || obs.Proof().CollectionID != rows[0].Proof().CollectionID || !obs.RecordedAt.Equal(rows[0].RecordedAt) {
			t.Fatalf("inconsistent result %d: %v", i, errs[i])
		}
		if obs.Receipt.Source == cache.SourceCollected {
			fresh++
		} else if obs.Receipt.Source != cache.SourceReused || !obs.Cached {
			t.Fatal("missing reuse provenance")
		}
	}
	if fresh != 1 {
		t.Fatalf("live results = %d", fresh)
	}
	if _, err := c.ReadWithin(ctx, d, 0); err != nil || dial.dials.Load() != 2 {
		t.Fatalf("explicit refresh: %v", err)
	}
}

func TestReadWithinNeverFallsBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := &witnessedSession{configSession: &configSession{}, identity: cache.IdentityMatched}
	port := &dialer{session: s}
	c, d, _ := openSource(t, port)
	s.raw = capture.Capture{Host: d.Mgmt, Outputs: []capture.Output{{Command: "config", Raw: "synthetic", RecordedAt: time.Now().UTC().Add(-time.Minute)}}}
	if _, err := c.ReadWithin(ctx, d, 0); err != nil {
		t.Fatal(err)
	}
	s.identity = cache.IdentityMismatch
	for _, age := range []time.Duration{time.Second, time.Hour} {
		obs, err := c.ReadWithin(ctx, d, age)
		if failure.Primary(err) != failure.CodeDrifted || obs.Text != "" || obs.Cached {
			t.Fatalf("failed identity accepted for %v: %v", age, err)
		}
	}
	if port.opens != 3 {
		t.Fatal("failed refresh was ignored")
	}
}
