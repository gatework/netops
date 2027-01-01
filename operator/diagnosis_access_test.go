package operator_test

import (
	"testing"

	"github.com/gatework/netops/v2/operator"
)

func TestDiagnosisAccessOnlyNarrows(t *testing.T) {
	t.Parallel()
	base := t.Context()
	if operator.DiagnosisAccessFromContext(base) != (operator.DiagnosisAccess{}) {
		t.Fatal("unbound call has implicit grants")
	}
	first := operator.DiagnosisAccess{Account: true, AddressRegistration: true}
	ctx := operator.WithDiagnosisAccess(base, first)
	next := operator.WithDiagnosisAccess(ctx, operator.DiagnosisAccess{AddressRegistration: true, PolicySnapshot: true, StationHistory: true})
	if operator.DiagnosisAccessFromContext(ctx) != first ||
		operator.DiagnosisAccessFromContext(next) != (operator.DiagnosisAccess{AddressRegistration: true}) {
		t.Fatal("nested call widened or mutated its parent's grants")
	}
	if operator.DiagnosisAccessFromContext(operator.WithDiagnosisAccess(next, operator.DiagnosisAccess{})) != (operator.DiagnosisAccess{}) {
		t.Fatal("nested call retained a revoked grant")
	}
}

func TestDiagnosisHistoryAccess(t *testing.T) {
	t.Parallel()
	allowed := operator.DiagnosisAccess{StationHistory: true}
	ctx := operator.WithDiagnosisAccess(t.Context(), allowed)
	nested := operator.WithDiagnosisAccess(ctx, allowed)
	if !operator.DiagnosisAccessFromContext(nested).StationHistory {
		t.Fatal("authorized nested call lost its history grant")
	}
	narrowed := operator.WithDiagnosisAccess(nested, operator.DiagnosisAccess{})
	if operator.DiagnosisAccessFromContext(narrowed).StationHistory || operator.DiagnosisAccessFromContext(operator.WithDiagnosisAccess(narrowed, allowed)).StationHistory {
		t.Fatal("nested call restored a revoked history grant")
	}
}
