package operator

import (
	_ "embed"
	"encoding/json"
)

//go:embed navigation.json
var navigation []byte

// NavigationRoutes declares the compact catalog controls. The host binds them
// to its visible descriptors. A delegated invocation checks the target's own
// effect, schema, permissions and execution limits.
func (Operation) NavigationRoutes() []Operation {
	var routes []Operation
	if err := json.Unmarshal(navigation, &routes); err != nil {
		panic("operator: invalid embedded navigation routes")
	}
	return routes
}
