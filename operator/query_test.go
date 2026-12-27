package operator_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/term"
)

func TestBindQuery(t *testing.T) {
	t.Parallel()
	type request struct {
		Key uint64 `json:"key"`
	}
	type response struct {
		Match uint64 `json:"match"`
	}
	calls := 0
	op := operator.BindQuery(operator.Operation{ID: "demo.lookup", Effect: "read"}, func(_ context.Context, in request) (response, error) {
		calls++
		return response{Match: in.Key}, nil
	})
	r, err := operator.NewRegistry([]operator.Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	ctx := term.WithRequest(t.Context())
	for _, params := range []map[string]any{{}, {"key": 1, "other": true}, {"key": "1"}, {"key": -1}} {
		if _, err = r.Call(ctx, op.ID, params, nil); !errors.Is(err, operator.ErrArguments) {
			t.Fatalf("params %#v: %v", params, err)
		}
	}
	const key = uint64(1)<<63 + 1
	doc, err := r.Call(ctx, op.ID, map[string]any{"key": json.Number("9223372036854775809")}, nil)
	if err != nil || calls != 1 || doc["result"] != (response{Match: key}) || doc["request_id"] != term.RequestID(ctx) || doc["operation"] != op.ID || doc["schema"] != term.OperationSchema {
		t.Fatalf("%+v, calls=%d err=%v", doc, calls, err)
	}
}
