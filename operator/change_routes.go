package operator

import "strings"

// ManagedRoutes declares the HTTP prepare and execute tools for a native change
// provider. The hosting service binds the independent approval journal before
// registration. Neither operation is included in the standalone CLI catalog.
func (op Operation) ManagedRoutes() []Operation {
	if op.managed == nil && op.managedRunner == nil {
		return nil
	}
	permission := "deploy"
	if op.managed != nil && op.managed.rollback {
		permission = "deploy|rollback"
	}
	base := strings.TrimSuffix(op.ID, ".apply")
	return []Operation{
		managedRoute(base+".prepare", permission, "Prepare the reviewed native plan for independent operator confirmation.", "reference", "^[0-9a-f]{64}$"),
		managedRoute(base+".execute", permission, "Execute the confirmed change once or return its existing execution state.", "change_id", "^[0-9a-f]{32}$"),
	}
}

type managedState struct {
	ChangeID  string   `json:"change_id"`
	Status    string   `json:"status"`
	Reference string   `json:"reference"`
	Digest    string   `json:"digest"`
	Action    string   `json:"action"`
	Targets   []string `json:"targets"`
	Receipt   string   `json:"receipt,omitempty"`
}

func managedRoute(id, permission, description, input, pattern string) Operation {
	return Operation{ID: id, Description: description, Effect: "deploy", managedScope: "change", managedPermission: permission,
		InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{input}, "properties": map[string]any{
			input: map[string]any{"type": "string", "pattern": pattern},
		}}, OutputSchema: ResultSchemaFor[managedState]()}
}
