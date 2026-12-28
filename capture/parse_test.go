package capture_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/parse"
)

func TestParseFailure(t *testing.T) {
	t.Parallel()
	if capture.ParseError("read", nil) != nil || capture.ParseFailure(nil) != failure.CodeUnset {
		t.Fatal("successful decode returned an error")
	}
	for _, tc := range []struct {
		err  error
		want failure.Code
	}{
		{context.Canceled, failure.CodeCancelled},
		{context.DeadlineExceeded, failure.CodeTimeout},
		{&parse.LimitError{Resource: "lines", Limit: 1, Observed: 2}, failure.CodeLimit},
		{failure.New(failure.CodeTimeout, "read"), failure.CodeTimeout},
		{parse.ErrLineRange, failure.CodeUnset},
	} {
		cause := fmt.Errorf("private: %w", tc.err)
		if code := capture.ParseFailure(cause); code != tc.want {
			t.Errorf("%v: got %s, want %s", tc.err, code, tc.want)
		}
		err := capture.ParseError("read", cause)
		if !errors.Is(err, tc.err) || failure.Primary(err) != cmp.Or(tc.want, failure.CodeInvalid) || strings.Contains(err.Error(), "private") {
			t.Errorf("%v: got %v", tc.err, err)
		}
	}
}
