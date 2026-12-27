package operator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/gatework/netops/v2/budget"
	"github.com/gatework/netops/v2/job"
)

// WatchSession binds declared watch operations to the lifetime of a local
// client connection. A watch takes a snapshot of its JSON arguments before
// returning a ticket. Closing the session cancels and joins every owned worker.
func WatchSession(ops []Operation) ([]Operation, func()) {
	w := &watches{runs: map[string]*watchRun{}}
	ops = slices.Clone(ops)
	for i, op := range ops {
		if op.Effect == "watch" && op.Invoke != nil {
			run := op.Invoke
			properties, _ := op.OutputSchema["properties"].(map[string]any)
			declared, _ := properties["result_version"].(map[string]any)
			version, _ := declared["const"].(int)
			if version < 1 {
				version = 1
			}
			ops[i].OutputSchema = ResultSchemaFor[watchRun]()
			ops[i] = ops[i].WithResultVersions(version)
			ops[i].Invoke = func(ctx context.Context, input map[string]any) (map[string]any, error) {
				ticket, err := w.start(ctx, op.ID, input, run)
				if err == nil {
					ticket["result_version"] = version
				}
				return ticket, err
			}
		}
	}
	for _, action := range []string{"status", "cancel"} {
		op := Operation{ID: "netops.watch." + action, Effect: "read", Description: "按任务 ID 查看本地监听状态与已完成轮数",
			InputSchema: map[string]any{"type": "object", "required": []string{"id"}, "additionalProperties": false, "properties": map[string]any{"id": map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$"}}}, OutputSchema: ResultSchemaFor[watchRun]()}
		if action == "cancel" {
			op.Effect = "cancel"
			op.Description = "请求停止该客户端启动的监听任务"
		}
		op.Invoke = func(ctx context.Context, args map[string]any) (map[string]any, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			id, _ := args["id"].(string)
			return w.inspect(id, action)
		}
		ops = append(ops, op)
	}
	return ops, w.close
}

type watches struct {
	mu       sync.Mutex
	wg       sync.WaitGroup
	runs     map[string]*watchRun
	finished []string
	closed   bool
}

// Snapshot values are copied under the session mutex before returning.
type watchRun struct {
	cancel    context.CancelFunc
	ID        string    `json:"id"`
	Operation string    `json:"operation"`
	State     string    `json:"state"`
	Started   time.Time `json:"started"`
	Finished  time.Time `json:"finished,omitzero"`
	Rounds    int       `json:"rounds"`
	Last      *job.Run  `json:"last_round,omitempty"`
}

// The ticket outlives the request that created it. A service allowance,
// including its deadline, covers the whole watch, not each round.
func watchContext(caller context.Context) (context.Context, context.CancelFunc) {
	ctx := context.WithoutCancel(caller)
	if d, ok := caller.Deadline(); ok && budget.FromContext(caller) != nil {
		return context.WithDeadline(ctx, d)
	}
	return context.WithCancel(ctx)
}

func (w *watches) start(caller context.Context, op string, input map[string]any, run func(context.Context, map[string]any) (map[string]any, error)) (map[string]any, error) {
	if err := caller.Err(); err != nil {
		return nil, err
	}
	args := cloneJSONObject(input)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil, errors.New("operator: watch session closed")
	}
	var b [16]byte
	rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	// Foreground invocation ends after the ticket is returned. The session
	// and the explicit cancellation operation now own the watcher.
	ctx, cancel := watchContext(caller)
	r := &watchRun{cancel: cancel, ID: id, Operation: op, State: "running", Started: time.Now().UTC()}
	w.runs[id] = r
	ctx = job.Observe(ctx, func(round job.Run) {
		w.mu.Lock()
		defer w.mu.Unlock()
		r.Rounds++
		r.Last = cloneRound(round)
	})
	w.wg.Go(func() {
		defer cancel()
		// A detached provider is outside the foreground panic boundary.
		// Neither a panic nor Goexit may leave a permanent running ticket.
		var out map[string]any
		var err error
		defer func() {
			_ = recover()
			w.finish(ctx, r, out, err)
		}()
		out, err = run(ctx, args)
	})
	return watchResult(op, r), nil
}

func (w *watches) finish(ctx context.Context, r *watchRun, out map[string]any, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r.Finished = time.Now().UTC()
	switch {
	case ctx.Err() != nil:
		r.State = "cancelled"
	case err != nil || out["status"] != "ok":
		r.State = "failed"
	default:
		r.State = "succeeded"
	}
	w.finished = append(w.finished, r.ID)
	const keep = 128
	if len(w.finished) > keep {
		delete(w.runs, w.finished[0])
		w.finished = w.finished[1:]
	}
}

func (w *watches) inspect(id, action string) (map[string]any, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.runs[id]
	if !ok {
		return nil, errors.New("operator: watch ID is unknown in this session")
	}
	if action == "cancel" && r.State == "running" {
		r.State = "cancelling"
		r.cancel()
	}
	return watchResult("netops.watch."+action, r), nil
}

func cloneRound(round job.Run) *job.Run {
	round.Codes = slices.Clone(round.Codes)
	return &round
}

func watchResult(op string, r *watchRun) map[string]any {
	view := *r
	if r.Last != nil {
		view.Last = cloneRound(*r.Last)
	}
	return result(op, "ok", view, []any{}, []any{}, []any{map[string]any{"operation": "netops.watch.status", "arguments": map[string]any{"id": r.ID}}})
}

func (w *watches) close() {
	w.mu.Lock()
	w.closed = true
	for _, r := range w.runs {
		r.cancel()
	}
	w.mu.Unlock()
	w.wg.Wait()
}
