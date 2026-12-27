package authz

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/gatework/netops/v2/device"
)

// Permission is one kind of operation.
type Permission string

// Permissions. Admin implies every other permission.
const (
	PermView     Permission = "view"     // read reports and stored evidence
	PermCollect  Permission = "collect"  // log in and run read-only commands
	PermBackup   Permission = "backup"   // archive configurations
	PermPlan     Permission = "plan"     // create change plans
	PermApprove  Permission = "approve"  // approve plans of others
	PermDeploy   Permission = "deploy"   // execute plans
	PermRollback Permission = "rollback" // undo executed plans
	PermAdmin    Permission = "admin"
)

// Valid reports whether p is known.
func (p Permission) Valid() bool {
	switch p {
	case PermView, PermCollect, PermBackup, PermPlan, PermApprove, PermDeploy, PermRollback, PermAdmin:
		return true
	}
	return false
}

// ErrDenied reports a refused operation; *DeniedError wraps it.
var ErrDenied = errors.New("authz: denied")

// DeniedError explains a refusal.
type DeniedError struct {
	Actor      string
	Permission Permission
	Device     string // empty for fleet-wide operations
	Reason     string // "no_role", "no_permission", "out_of_scope"
}

func (d *DeniedError) Error() string {
	if d.Device == "" {
		return fmt.Sprintf("authz: %s may not %s (%s)", d.Actor, d.Permission, d.Reason)
	}
	return fmt.Sprintf("authz: %s may not %s %s (%s)", d.Actor, d.Permission, d.Device, d.Reason)
}

// Unwrap makes errors.Is(err, ErrDenied) true.
func (d *DeniedError) Unwrap() error { return ErrDenied }

// Role grants permissions on the devices its scope selects.
type Role struct {
	Name        string       `yaml:"name" json:"name"`
	Permissions []Permission `yaml:"permissions" json:"permissions"`
	// Scope is device selector clauses; empty means every device.
	Scope []string `yaml:"scope" json:"scope,omitempty"`
}

// Policy declares the roles and bindings passed to Compile.
type Policy struct {
	// AllowAll grants every permission to everyone; set it explicitly for
	// single-operator use.
	AllowAll bool   `yaml:"allow_all" json:"allow_all,omitempty"`
	Roles    []Role `yaml:"roles" json:"roles"`
	// Bindings maps an actor to role names.
	Bindings map[string][]string `yaml:"bindings" json:"bindings"`
}

// CompiledPolicy is an immutable set of grants. Its zero value denies access.
type CompiledPolicy struct {
	allowAll bool
	grants   map[string][]grant
}

type grant struct {
	permissions []Permission
	selector    device.Selector
}

// Decode reads exactly one policy document.
func Decode(body []byte) (CompiledPolicy, error) {
	var p Policy
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return CompiledPolicy{}, fmt.Errorf("authz: decode: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return CompiledPolicy{}, errors.New("authz: unexpected trailing document")
	}
	return Compile(p)
}

// Compile validates the policy and takes ownership of an independent snapshot.
func Compile(p Policy) (CompiledPolicy, error) {
	roles := make(map[string]grant, len(p.Roles))
	for i, r := range p.Roles {
		if _, dup := roles[r.Name]; dup || r.Name == "" || r.Name != strings.TrimSpace(r.Name) {
			return CompiledPolicy{}, fmt.Errorf("authz: role %d: invalid or duplicate name", i)
		}
		for _, perm := range r.Permissions {
			if !perm.Valid() {
				return CompiledPolicy{}, fmt.Errorf("authz: role %s: unknown permission %q", r.Name, perm)
			}
		}
		sel, err := device.ParseSelection(r.Scope, nil)
		if err != nil {
			return CompiledPolicy{}, fmt.Errorf("authz: role %s: %w", r.Name, err)
		}
		roles[r.Name] = grant{slices.Clone(r.Permissions), sel}
	}
	out := CompiledPolicy{allowAll: p.AllowAll, grants: make(map[string][]grant, len(p.Bindings))}
	for _, actor := range slices.Sorted(maps.Keys(p.Bindings)) {
		if actor == "" || actor != strings.TrimSpace(actor) {
			return CompiledPolicy{}, errors.New("authz: invalid actor")
		}
		for _, name := range p.Bindings[actor] {
			g, ok := roles[name]
			if !ok {
				return CompiledPolicy{}, fmt.Errorf("authz: actor %s is bound to unknown role %q", actor, name)
			}
			out.grants[actor] = append(out.grants[actor], g)
		}
	}
	return out, nil
}

func (g grant) grants(p Permission) bool {
	return p.Valid() && (slices.Contains(g.permissions, PermAdmin) || slices.Contains(g.permissions, p))
}

// Authorize allows actor to perform p on d, or returns a *DeniedError.
func (p CompiledPolicy) Authorize(actor string, perm Permission, d device.Device) error {
	if p.allowAll && perm.Valid() {
		return nil
	}
	roles := p.grants[actor]
	deny := func(reason string) error {
		return &DeniedError{Actor: actor, Permission: perm, Device: d.ID, Reason: reason}
	}
	if len(roles) == 0 {
		return deny("no_role")
	}
	granted := false
	for _, r := range roles {
		if !r.grants(perm) {
			continue
		}
		granted = true
		if r.selector.Match(d) {
			return nil
		}
	}
	if granted {
		return deny("out_of_scope")
	}
	return deny("no_permission")
}

// Permits reports whether actor holds perm on at least some devices, for
// fleet-wide operations such as viewing reports.
func (p CompiledPolicy) Permits(actor string, perm Permission) bool {
	if p.allowAll && perm.Valid() {
		return true
	}
	return slices.ContainsFunc(p.grants[actor], func(r grant) bool { return r.grants(perm) })
}

// Filter returns the devices actor may perform perm on, and the refused
// ones.
func (p CompiledPolicy) Filter(actor string, perm Permission, devices []device.Device) (allowed []device.Device, denied []error) {
	for _, d := range devices {
		if err := p.Authorize(actor, perm, d); err != nil {
			denied = append(denied, err)
			continue
		}
		allowed = append(allowed, d)
	}
	return allowed, denied
}
