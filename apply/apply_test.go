package apply_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gatework/netops/apply"
	"github.com/gatework/netops/change"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/internal/fake"
	"github.com/gatework/netops/secret"
)

type journal struct {
	mu      sync.Mutex
	records []apply.Record
	failAt  int // 1-based write that fails; 0 never
}

func (j *journal) Write(_ context.Context, r apply.Record) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.records)+1 == j.failAt {
		j.failAt = 0
		return errors.New("disk full")
	}
	j.records = append(j.records, r)
	return nil
}

func (j *journal) statuses() []apply.Status {
	var out []apply.Status
	for _, r := range j.records {
		if len(out) == 0 || out[len(out)-1] != r.Status {
			out = append(out, r.Status)
		}
	}
	return out
}

type session struct {
	cfg      fake.Config
	failRead int
	reads    int
	failCmd  int
	writes   []string
}

func (s *session) Read(context.Context) (fake.Config, error) {
	s.reads++
	if s.reads == s.failRead {
		return nil, failure.New(failure.CodeTimeout, "read")
	}
	return slices.Clone(s.cfg), nil
}

func (s *session) Write(_ context.Context, c change.Command) error {
	s.writes = append(s.writes, c.Text)
	if len(s.writes) == s.failCmd {
		return failure.New(failure.CodeClosed, "write")
	}
	s.cfg = append(s.cfg, c.Text)
	return nil
}

var created = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func newPlan(t *testing.T, base fake.Config, line string) *change.Plan[fake.Config] {
	t.Helper()
	p, err := fake.NewPlan(change.Meta{ID: "p1", Created: created},
		device.Device{ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1")}, base,
		fake.AddLine{Line: line})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func run(ctx context.Context, s apply.Session[fake.Config], req apply.Request[fake.Config]) (apply.Record, error) {
	a, err := apply.Begin(ctx, req)
	if err != nil {
		return apply.Record{}, err
	}
	_, err = a.Execute(ctx, s)
	return a.Finalize(ctx, apply.StageVerify, err, nil)
}

func TestAttempt(t *testing.T) {
	t.Parallel()
	base := fake.Config{"hostname sw1"}
	tests := []struct {
		name     string
		cfg      fake.Config
		mode     apply.Mode
		failRead int
		failCmd  int
		failJrnl int
		status   apply.Status
		code     failure.Code
		writes   int
	}{
		{name: "verified", cfg: base, status: apply.StatusVerified, writes: 1},
		{name: "already satisfied", cfg: fake.Config{"hostname sw1", "ntp 1"}, status: apply.StatusSatisfied},
		{name: "dry run writes nothing", cfg: base, mode: apply.ModeDryRun, status: apply.StatusDryRun},
		{name: "drift refused", cfg: fake.Config{"hostname other"}, status: apply.StatusFailed, code: failure.CodeDrifted},
		{name: "read failure before writing", cfg: base, failRead: 1, status: apply.StatusFailed, code: failure.CodeTimeout},
		{name: "write failure is uncertain", cfg: base, failCmd: 1, status: apply.StatusUncertain, code: failure.CodeClosed, writes: 1},
		{name: "verify read failure is uncertain", cfg: base, failRead: 2, status: apply.StatusUncertain, code: failure.CodeTimeout, writes: 1},
		{name: "planned record not persisted", cfg: base, failJrnl: 1, status: apply.StatusFailed, code: failure.CodeStorage},
		{name: "intent not persisted", cfg: base, failJrnl: 2, status: apply.StatusFailed, code: failure.CodeStorage},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			j := &journal{failAt: tc.failJrnl}
			s := &session{cfg: tc.cfg, failRead: tc.failRead, failCmd: tc.failCmd}
			rec, err := run(t.Context(), s, apply.Request[fake.Config]{
				Plan: newPlan(t, base, "ntp 1"), Journal: j, Mode: cmp.Or(tc.mode, apply.ModeExecute),
				Now: func() time.Time { return created },
			})
			if tc.failJrnl == 1 {
				if failure.Primary(err) != failure.CodeStorage || s.reads != 0 || len(s.writes) > 0 {
					t.Fatal("failed begin reached session")
				}
				return
			}
			if rec.Status != tc.status || rec.Failure != tc.code || len(s.writes) != tc.writes {
				t.Errorf("status %s code %s writes %d, err %v", rec.Status, rec.Failure, len(s.writes), err)
			}
			if (err == nil) != rec.Status.Success() {
				t.Errorf("error %v disagrees with status %s", err, rec.Status)
			}
			last := j.records[len(j.records)-1]
			if last.Status != rec.Status {
				t.Errorf("journal ends at %s", last.Status)
			}
		})
	}
}

func TestAttempt_journalsIntentBeforeWriting(t *testing.T) {
	t.Parallel()
	j := &journal{}
	_, err := run(t.Context(), &session{}, apply.Request[fake.Config]{
		Mode: apply.ModeExecute, Plan: newPlan(t, fake.Config{}, "ntp 1"), Journal: j,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []apply.Status{apply.StatusPlanned, apply.StatusExecuting, apply.StatusVerified}
	if got := j.statuses(); !slices.Equal(got, want) {
		t.Errorf("journal %v", got)
	}
	intent := j.records[1]
	if intent.Pending == nil || *intent.Pending != 0 || intent.Acked != 0 {
		t.Errorf("intent record %+v", intent)
	}
}

func TestAttempt_redactsCommands(t *testing.T) {
	t.Parallel()
	j := &journal{}
	_, _ = run(t.Context(), &session{}, apply.Request[fake.Config]{
		Mode: apply.ModeExecute, Plan: newPlan(t, fake.Config{}, "snmp community s3cr3t-value"), Journal: j,
		Redact: secret.NewRedactor(0, secret.New("s3cr3t-value")),
	})
	for _, r := range j.records {
		if strings.Contains(strings.Join(r.Commands, " "), "s3cr3t") {
			t.Fatal("secret journaled")
		}
	}
}

func TestAttemptOnce(t *testing.T) {
	t.Parallel()
	j, s := &journal{}, &session{}
	a, err := apply.Begin(t.Context(), apply.Request[fake.Config]{Plan: newPlan(t, nil, "ntp 1"), Mode: apply.ModeExecute, Journal: j})
	if err != nil {
		t.Fatal(err)
	}
	copied := *a
	if _, err := a.Execute(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := copied.Execute(t.Context(), s); !errors.Is(err, apply.ErrProtocol) || len(s.writes) != 1 {
		t.Fatal("replay")
	}
	rec, err := a.Finalize(t.Context(), apply.StageVerify, nil, failure.New(failure.CodeClosed, "close"))
	if err == nil || rec.Status != apply.StatusUncertain || !rec.Observed.Valid() {
		t.Fatalf("close: %+v, %v", rec, err)
	}
	if _, err := a.Finalize(t.Context(), apply.StageVerify, nil, nil); !errors.Is(err, apply.ErrProtocol) {
		t.Fatal("second finalization")
	}
}

func ExampleBegin() {
	p, _ := fake.NewPlan(change.Meta{ID: "p1", Created: created},
		device.Device{ID: "sw1", Mgmt: netip.MustParseAddr("192.0.2.1")}, fake.Config{},
		fake.AddLine{Line: "ntp server 192.0.2.1"})
	ctx := context.Background()
	a, err := apply.Begin(ctx, apply.Request[fake.Config]{Mode: apply.ModeExecute, Plan: p, Journal: &journal{}})
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = a.Execute(ctx, &session{})
	rec, err := a.Finalize(ctx, apply.StageVerify, err, nil)
	fmt.Println(rec.Status, rec.Acked, err)
	// Output: verified 1 <nil>
}

func TestExplicitModeAndCloseReceipt(t *testing.T) {
	j := &journal{}
	s := &session{}
	p := newPlan(t, fake.Config{}, "ntp 1")
	_, err := run(t.Context(), &session{}, apply.Request[fake.Config]{Plan: p, Journal: j})
	if !errors.Is(err, apply.ErrProtocol) || len(s.writes) != 0 || len(j.records) != 0 {
		t.Fatal("missing mode admitted")
	}
	a, err := apply.Begin(t.Context(), apply.Request[fake.Config]{Plan: p, Mode: apply.ModeExecute, Journal: j})
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Execute(t.Context(), s)
	j.failAt = len(j.records) + 1
	r, err := a.Finalize(t.Context(), apply.StageVerify, err, context.Canceled)
	if !errors.Is(err, context.Canceled) || r.Status != apply.StatusUncertain || r.Unconfirmed || !slices.Contains(failure.Classify(err), failure.CodeStorage) {
		t.Fatalf("close and journal failure: %+v, %v", r, err)
	}
}

type batchSession struct {
	session
	reviews int
}

func (s *batchSession) PrepareWrites(_ context.Context, commands []change.Command) error {
	s.reviews++
	commands[0].Text = "unexpected"
	return nil
}

func TestAttemptFreezesCommandsAndSkipsUnneededReviews(t *testing.T) {
	t.Parallel()
	base := fake.Config{"hostname sw1"}
	for _, tc := range []struct {
		name string
		mode apply.Mode
		cfg  fake.Config
		want []string
	}{
		{"execute", apply.ModeExecute, base, []string{"ntp 1"}},
		{"dry run", apply.ModeDryRun, base, nil},
		{"satisfied", apply.ModeExecute, fake.Config{"hostname sw1", "ntp 1"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &batchSession{session: session{cfg: slices.Clone(tc.cfg)}}
			r, err := run(t.Context(), s, apply.Request[fake.Config]{Plan: newPlan(t, base, "ntp 1"), Mode: tc.mode, Journal: &journal{}})
			if err != nil || !r.Status.Success() || s.reviews != len(tc.want) || !slices.Equal(s.writes, tc.want) || !slices.Equal(r.Commands, []string{"ntp 1"}) {
				t.Fatalf("reviews=%d writes=%v record=%+v err=%v", s.reviews, s.writes, r, err)
			}
		})
	}
}

type cancelIntent struct {
	journal
	cancel context.CancelFunc
}

func (j *cancelIntent) Write(ctx context.Context, r apply.Record) error {
	if r.Pending != nil || len(r.Steps) > 0 {
		j.cancel()
	}
	return j.journal.Write(ctx, r)
}

func TestCancelAfterDurableIntent(t *testing.T) {
	t.Parallel()
	for _, checkpoint := range []bool{false, true} {
		t.Run(fmt.Sprint(checkpoint), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			j := &cancelIntent{cancel: cancel}
			a, err := apply.Begin(ctx, apply.Request[fake.Config]{Plan: newPlan(t, nil, "ntp 1"), Journal: j, Mode: apply.ModeExecute})
			if err != nil {
				t.Fatal(err)
			}
			s := &session{}
			if checkpoint {
				err = a.Checkpoint(ctx, "before", func(context.Context) error { t.Fatal("checkpoint sent after cancellation"); return nil })
			} else {
				_, err = a.Execute(ctx, s)
			}
			rec, err := a.Finalize(ctx, apply.StagePrecheck, err, nil)
			if !errors.Is(err, context.Canceled) || rec.Sent() || rec.Status != apply.StatusFailed || rec.Unconfirmed || len(s.writes) != 0 || len(j.records) != 3 || !j.records[1].Sent() {
				t.Fatal(rec, err, j.records)
			}
		})
	}
}

func TestReentrantCallbacksCannotReplayOrFinalize(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a, err := apply.Begin(ctx, apply.Request[fake.Config]{Plan: newPlan(t, nil, "ntp 1"), Journal: &journal{}, Mode: apply.ModeExecute})
	if err != nil {
		t.Fatal(err)
	}
	s := &session{}
	err = a.Checkpoint(ctx, "before", func(ctx context.Context) error {
		if r := a.Record(); r.Status != apply.StatusPlanned {
			t.Fatal(r)
		}
		if _, err := a.Execute(ctx, s); !errors.Is(err, apply.ErrProtocol) {
			t.Fatal(err)
		}
		if _, err := a.Finalize(ctx, apply.StageCheckpoint, nil, nil); !errors.Is(err, apply.ErrProtocol) {
			t.Fatal(err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Execute(ctx, s); err != nil {
		t.Fatal(err)
	}
	if r, err := a.Finalize(ctx, apply.StageVerify, nil, nil); err != nil || r.Status != apply.StatusVerified || len(s.writes) != 1 {
		t.Fatal(r, err)
	}
}
