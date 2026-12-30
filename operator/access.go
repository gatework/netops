// Package operator carries the access declaration alongside its bound route.
package operator

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/device"
)

// AccessGroup declares the transport permission and target resolution for the named operations.
// Effect also pins the reviewed native side effect. Unlisted operations stay private.
type AccessGroup struct {
	Effect, Permission, Scope, Names string
}

// DeclareAccess binds reviewed access requirements to this module's native routes.
func DeclareAccess(ops []Operation, groups []AccessGroup) []Operation {
	ops = slices.Clone(ops)
	for i, op := range ops {
		ops[i].managedPermission, ops[i].managedScope = "", ""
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

// WithSensitiveRead requires an explicit native sensitive_read grant before
// Registry.Call can invoke this operation. The effect remains read so that
// approved readers use the normal query transport. A managed access declaration
// still determines the scope and visibility at the transport boundary.
func (op Operation) WithSensitiveRead() Operation {
	op.requiresSensitiveRead = true
	return op
}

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

// WithAddressSelection declares that this route checks DeviceAuthorization for
// every physical device it contacts, including every scheduled watch round.
func (op Operation) WithAddressSelection() Operation {
	op.addressSelection = true
	return op
}

// FreezeAddresses enforces the address set reserved for this invocation. A
// provider without the declaration requires a fleet-wide reservation.
func (op Operation) FreezeAddresses(ctx context.Context, addresses []netip.Addr) (context.Context, bool) {
	if !op.addressSelection || len(addresses) == 0 {
		return ctx, false
	}
	previous := DeviceAuthorization(ctx)
	allowed := make(map[netip.Addr]bool, len(addresses))
	for _, addr := range addresses {
		allowed[addr.Unmap()] = true
	}
	module, _, _ := strings.Cut(op.ID, ".")
	return op.WithDeviceAuthorization(ctx, func(source string, d device.Device) bool {
		return source == module && allowed[d.Mgmt.Unmap()] && (previous == nil || previous(source, d))
	}), true
}
