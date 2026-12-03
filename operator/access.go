// Package operator carries the access declaration alongside its bound route.
package operator

import (
	"context"
	"slices"
	"strings"

	"github.com/gatework/netops/device"
)

// AccessGroup declares the transport permission and target resolution for the named operations.
// Effect also pins the reviewed native side effect. Unlisted operations stay private.
type AccessGroup struct {
	Effect, Permission, Scope, Names string
}

// DeclareAccess binds reviewed access requirements to this module's native routes.
func DeclareAccess(ops []Operation, groups []AccessGroup) []Operation {
	for i, op := range ops {
		_, name, _ := strings.Cut(op.ID, ".")
		for _, g := range groups {
			if op.Effect == g.Effect && slices.Contains(strings.Fields(g.Names), name) {
				ops[i].managedPermission = g.Permission
				ops[i].managedScope = g.Scope
				break
			}
		}
	}
	return ops
}

// ManagedAccess returns the permission and target resolution for a managed deployment.
func (op Operation) ManagedAccess() (string, string) { return op.managedPermission, op.managedScope }

type authorizationKey struct{}

// WithDeviceAuthorization binds per-source checks for aggregations to this invocation.
func (op Operation) WithDeviceAuthorization(ctx context.Context, allow func(string, device.Device) bool) context.Context {
	return context.WithValue(ctx, authorizationKey{}, allow)
}

// DeviceAuthorization returns the authorization filter for managed queries.
func DeviceAuthorization(ctx context.Context) func(string, device.Device) bool {
	allow, _ := ctx.Value(authorizationKey{}).(func(string, device.Device) bool)
	return allow
}
