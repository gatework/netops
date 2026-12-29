package admission_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gatework/netops/v2/admission"
)

func TestRefreshHistory(t *testing.T) {
	t.Parallel()
	cfg := config(t.TempDir())
	open := func(auto bool) (context.Context, func()) {
		t.Helper()
		ctx, finish := start(t, cfg)
		scoped, flush, err := admission.Refresh(ctx, time.Hour, auto)
		if err != nil {
			t.Fatal(err)
		}
		return scoped, func() { flush(); finish() }
	}
	ctx, done := open(true)
	admission.RecordConnection(ctx, "bad", errors.New("timeout"))
	admission.RecordConnection(ctx, "cancelled", context.Canceled)
	failure, after := admission.RetryFailure(ctx, "bad")
	if failure.IsZero() || after != time.Hour {
		t.Fatal(failure, after)
	}
	done()
	for range 2 {
		ctx, done := open(true)
		if stamp, _ := admission.RetryFailure(ctx, "bad"); !stamp.Equal(failure) {
			t.Fatal(stamp, failure)
		}
		for _, key := range []string{"other", "cancelled"} {
			if stamp, _ := admission.RetryFailure(ctx, key); !stamp.IsZero() {
				t.Fatal(key, stamp)
			}
		}
		done()
	}
	ctx, done = open(false)
	if stamp, _ := admission.RetryFailure(ctx, "bad"); !stamp.IsZero() {
		t.Fatal("manual retry blocked")
	}
	admission.RecordConnection(ctx, "bad", nil)
	done()
	ctx, done = open(true)
	defer done()
	if stamp, _ := admission.RetryFailure(ctx, "bad"); !stamp.IsZero() {
		t.Fatal("success did not clear backoff")
	}
}
