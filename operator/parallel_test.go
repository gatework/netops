package operator_test

import (
	"testing"

	"github.com/gatework/netops/v2/operator"
)

func TestInvocationParallelLimit(t *testing.T) {
	t.Parallel()
	outer := operator.WithParallelLimit(t.Context(), 8)
	for _, tc := range []struct{ requested, configured, nested, want int }{
		{24, 24, 0, 8}, {8, 3, 32, 3}, {4, 24, 8, 4}, {8, 0, 2, 2}, {0, 12, 8, 0},
	} {
		ctx := operator.WithParallelLimit(outer, tc.nested)
		if got := operator.LimitParallel(ctx, tc.requested, tc.configured); got != tc.want {
			t.Errorf("effective workers for %+v = %d", tc, got)
		}
	}
	if operator.LimitParallel(t.Context(), 24, 3) != 24 {
		t.Fatal("unbounded native flag precedence changed")
	}
}

func TestSensitiveReadIsExplicit(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]bool{"": false, "ip,mac,hostname,interface_description": false, "plan,save": false, "sensitive_read": true} {
		g, err := operator.ParseGrants(input)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := g.Permits("sensitive_read"); err != nil || ok != want {
			t.Errorf("grants %q: %t, %v", input, ok, err)
		}
	}
}
