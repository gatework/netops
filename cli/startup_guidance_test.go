package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/gatework/netops/v2/bootstrap"
)

func TestStartupGuidance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ field, want string }{
		{"layout_version", "settings doctor"},
		{"parallel", "collect.max_parallel"},
		{"environment", "--environment"},
		{"collect.modules.schedule.select", "settings validate"},
	} {
		got := startupDiagnostic(errors.Join(bootstrap.ErrConfig, bootstrap.ErrConfig, bootstrap.FieldError(tc.field)))
		if !strings.Contains(got, tc.want) || strings.Contains(got, "bootstrap:") || strings.Contains(got, "settings init") {
			t.Errorf("field %q got %q", tc.field, got)
		}
	}
}
