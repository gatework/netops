package operator

import (
	"fmt"
	"strings"
)

// Grants authorizes explicit, registered operation effects. Its zero value permits reads and human handoffs.
type Grants map[string]bool

// ParseGrants accepts the comma-separated grants used by Gatework front ends.
func ParseGrants(grants string) (Grants, error) {
	allowed := make(Grants)
	if grants == "" {
		return allowed, nil
	}
	for item := range strings.SplitSeq(grants, ",") {
		grant := strings.TrimSpace(item)
		if !isGrant(grant) && !IsIdentityField(grant) {
			return nil, fmt.Errorf("operator: unknown grant %q (use collect, plan, save, verify, sensitive_read or an explicit identity field)", grant)
		}
		allowed[grant] = true
	}
	return allowed, nil
}

func isGrant(grant string) bool {
	return grant == "collect" || grant == "plan" || grant == "save" || grant == "verify" || grant == "sensitive_read"
}

// Permits checks every component of a composite effect before invoking a provider.
func (granted Grants) Permits(effect string) (bool, error) {
	switch effect {
	case "read", "operator_cli", "cancel":
		return true, nil
	case "deploy":
		return granted["deploy"], nil
	case "watch":
		return granted["collect"], nil
	}
	allowed := true
	seen := make(map[string]bool)
	for grant := range strings.SplitSeq(effect, "+") {
		if !isGrant(grant) || seen[grant] {
			return false, fmt.Errorf("invalid operation effect %q", effect)
		}
		seen[grant] = true
		allowed = allowed && granted[grant]
	}
	return allowed, nil
}
