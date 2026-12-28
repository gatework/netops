package operator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"runtime/debug"
	"slices"
	"strings"
)

// Contract describes a public operation without retaining a handler, settings
// or a caller. Schema hashes deliberately exclude prose outside the schemas.
type Contract struct {
	ID          string `json:"id"`
	Effect      string `json:"effect"`
	Permission  string `json:"permission,omitempty"`
	Scope       string `json:"scope,omitempty"`
	Fingerprint string `json:"sha256"`
}

// DescribeContract hashes the public input/output and authorization contract.
func DescribeContract(op Operation) (Contract, error) {
	permission, scope := op.ManagedAccess()
	c := Contract{ID: op.ID, Effect: op.Effect, Permission: permission, Scope: scope}
	body, err := json.Marshal([]any{op.ID, op.Effect, permission, scope, op.InputSchema, op.OutputSchema, op.Route})
	if err != nil {
		return Contract{}, err
	}
	sum := sha256.Sum256(body)
	c.Fingerprint = hex.EncodeToString(sum[:])
	return c, nil
}

// CatalogStatus reports this executable's actual linked modules separately
// from the capabilities of the selected projection. It is not a grant.
type CatalogStatus struct {
	Main       string            `json:"main"`
	View       string            `json:"view"`
	Toolchain  string            `json:"toolchain"`
	Modules    map[string]string `json:"modules"`
	Operations []Contract        `json:"operations"`
}

// InspectCatalog never reads local configuration or unresolved replacement paths.
func InspectCatalog(view string, ops []Operation) (CatalogStatus, error) {
	status := CatalogStatus{View: view, Modules: map[string]string{}, Operations: make([]Contract, 0, len(ops))}
	if info, ok := debug.ReadBuildInfo(); ok {
		status.Toolchain = info.GoVersion
		if strings.HasPrefix(info.Main.Path, "github.com/gatework/") {
			status.Main = info.Main.Path
		}
		for _, m := range append(slices.Clone(info.Deps), &info.Main) {
			if !strings.HasPrefix(m.Path, "github.com/gatework/") {
				continue
			}
			v := m.Version
			if m.Replace != nil || v == "" || v == "(devel)" {
				v = "local"
			}
			status.Modules[m.Path] = v
		}
	}
	seen := make(map[string]bool, len(ops))
	for _, op := range ops {
		if op.ID == "" || seen[op.ID] {
			return CatalogStatus{}, errors.New("operator: missing or duplicate catalog ID")
		}
		seen[op.ID] = true
		c, err := DescribeContract(op)
		if err != nil {
			return CatalogStatus{}, err
		}
		status.Operations = append(status.Operations, c)
	}
	slices.SortFunc(status.Operations, func(a, b Contract) int { return strings.Compare(a.ID, b.ID) })
	return status, nil
}
