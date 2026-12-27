package operator

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/failure"
)

func TestSharedResultBudget(t *testing.T) {
	b, err := budget.New(budget.Limits{Result: 146})
	if err != nil {
		t.Fatal(err)
	}
	ctx := budget.WithContext(t.Context(), b)
	op := Operation{ID: "test.read", Effect: "read", InputSchema: map[string]any{"type": "object", "additionalProperties": false}, OutputSchema: map[string]any{"type": "object"}, Invoke: func(context.Context, map[string]any) (map[string]any, error) { return map[string]any{}, nil }}
	r, err := NewRegistry([]Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Call(ctx, op.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Call(ctx, op.ID, nil, nil); failure.Primary(err) != failure.CodeLimit {
		t.Errorf("nested native result bypassed limit: %v", err)
	}
	_, err = execute(ctx, func(_ context.Context, _ []string, w, _ io.Writer) int {
		_, _ = io.WriteString(w, strings.Repeat("x", 147))
		return 0
	}, op.ID, nil)
	if failure.Primary(err) != failure.CodeLimit {
		t.Errorf("CLI write lost overflow: %v", err)
	}
}

func TestBudgetedWatchKeepsDeadline(t *testing.T) {
	b, err := budget.New(budget.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	caller, cancel := context.WithTimeout(budget.WithContext(t.Context(), b), time.Minute)
	defer cancel()
	deadline, _ := caller.Deadline()
	seen := make(chan context.Context, 1)
	ops, drain := WatchSession([]Operation{{ID: "test.watch", Effect: "watch", Invoke: func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		seen <- ctx
		<-ctx.Done()
		return nil, ctx.Err()
	}}})
	defer drain()
	if _, err := ops[0].Invoke(caller, nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	ctx := <-seen
	d, ok := ctx.Deadline()
	if ctx.Err() != nil || !ok || !d.Equal(deadline) || budget.FromContext(ctx) != b {
		t.Fatal("session must own cancellation and retain the service deadline and budget")
	}
}
