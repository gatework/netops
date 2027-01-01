package operator

import "context"

// DiagnosisAccess records additional environment-wide read decisions made by
// the caller. None of these can be requested through operation arguments.
type DiagnosisAccess struct {
	Account             bool
	AddressRegistration bool
	PolicySnapshot      bool
	StationHistory      bool
}

type diagnosisAccessKey struct{}

// WithDiagnosisAccess binds optional sources to this call. A nested grant can
// only narrow an existing decision. Device scope must be checked separately.
func WithDiagnosisAccess(ctx context.Context, access DiagnosisAccess) context.Context {
	if previous, ok := ctx.Value(diagnosisAccessKey{}).(DiagnosisAccess); ok {
		access.Account = access.Account && previous.Account
		access.StationHistory = access.StationHistory && previous.StationHistory
		access.AddressRegistration = access.AddressRegistration && previous.AddressRegistration
		access.PolicySnapshot = access.PolicySnapshot && previous.PolicySnapshot
	}
	return context.WithValue(ctx, diagnosisAccessKey{}, access)
}

// DiagnosisAccessFromContext returns the bound grants, denying all optional sources by default.
func DiagnosisAccessFromContext(ctx context.Context) DiagnosisAccess {
	access, _ := ctx.Value(diagnosisAccessKey{}).(DiagnosisAccess)
	return access
}
