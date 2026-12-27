package bootstrap_test

import (
	"testing"

	"github.com/gatework/netops/v2/bootstrap"
)

func TestExecutionOwnerAgreement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ env, device, want string }{
		{"", "", ""}, {"cli", "", "cli"}, {"motor", "", "motor"}, {"", "cli", "cli"}, {"", "motor", "motor"},
		{"cli", "cli", "cli"}, {"cli", "motor", ""}, {"motor", "cli", ""}, {"unknown", "", ""}, {"", "other", ""},
	} {
		p := bootstrap.Environment{ExecutionOwner: tc.env}
		if got := p.OwnerFor(tc.device); got != tc.want {
			t.Fatalf("env=%q device=%q owner=%q", tc.env, tc.device, got)
		}
	}
}
