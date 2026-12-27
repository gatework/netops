package describe

import (
	"fmt"
	"maps"
	"slices"

	"github.com/gatework/netops/v2/change"
	"github.com/gatework/netops/v2/iface"
)

// Kind is the change kind of Change.
const Kind change.Kind = "describe.interfaces"

// Item sets the description of one interface.
type Item struct {
	Interface   string `json:"interface"`
	Description string `json:"description"`
}

// Change sets interface descriptions on one device. Its rollback restores
// the descriptions the device had when the change was rendered.
type Change struct {
	Platform string `json:"platform"`
	Items    []Item `json:"items"`
	names    iface.Names
	syntax   Syntax
}

var (
	_ change.Change[Model]     = Change{}
	_ change.Preserving[Model] = Change{}
)

// Change binds items to this trusted profile. The script still comes from
// the approved envelope during execution.
func (p Profile) Change(items ...Item) Change {
	return Change{Platform: p.Platform, Items: slices.Clone(items), names: p.Names, syntax: p.Syntax}
}

// Decoder binds a stored intent to a caller-supplied trusted profile.
// Profiles and executable syntax are never decoded from the intent.
func Decoder(lookup func(platform string) (Profile, error)) change.Decoder[Model] {
	base := change.DecodeAs[Model, Change](Kind)
	return change.Decoder[Model]{Kind: Kind, Decode: func(body []byte) (change.Change[Model], error) {
		if lookup == nil {
			return nil, ErrUnsupported
		}
		decoded, err := base.Decode(body)
		if err != nil {
			return nil, err
		}
		c, ok := decoded.(Change)
		if !ok {
			return nil, ErrInvalid
		}
		p, err := lookup(c.Platform)
		if err != nil || p.Platform != c.Platform || !p.Writable() {
			return nil, ErrUnsupported
		}
		return p.Change(c.Items...), nil
	}}
}

// Kind returns Kind.
func (Change) Kind() change.Kind { return Kind }

// Validate checks the change on its own.
func (c Change) Validate() error {
	if c.Platform == "" || !c.syntax.writable() {
		return ErrUnsupported
	}
	if len(c.Items) == 0 {
		return fmt.Errorf("%w: no interfaces", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, it := range c.Items {
		k := c.names.Key(it.Interface)
		switch {
		case !iface.Safe(it.Interface):
			return fmt.Errorf("%w: unsafe interface", ErrInvalid)
		case !ValidDescription(it.Description):
			return fmt.Errorf("%w: unsafe description", ErrInvalid)
		case seen[k]:
			return fmt.Errorf("%w: interface %s twice", ErrInvalid, it.Interface)
		}
		seen[k] = true
	}
	return nil
}

// Eligible requires the platform to match and every interface to exist.
func (c Change) Eligible(m Model) error {
	if m.Platform != c.Platform {
		return fmt.Errorf("%w: change for %s, device is %s", ErrInvalid, c.Platform, m.Platform)
	}
	for _, it := range c.Items {
		port, ok := m.Ports[c.names.Key(it.Interface)]
		if !ok || !iface.Safe(port.Name) || !c.names.Equal(port.Name, it.Interface) {
			return fmt.Errorf("%w: interface is not configured", ErrInvalid)
		}
		if port.Description != "" && !ValidDescription(port.Description) {
			return fmt.Errorf("%w: unsafe rollback description", ErrInvalid)
		}
	}
	return nil
}

// Satisfied reports whether every interface has its description.
func (c Change) Satisfied(m Model) bool {
	if len(c.Items) == 0 || c.Platform == "" || m.Platform != c.Platform {
		return false
	}
	for _, it := range c.Items {
		port, ok := m.Ports[c.names.Key(it.Interface)]
		if !ok || !c.names.Equal(port.Name, it.Interface) || port.Description != it.Description {
			return false
		}
	}
	return true
}

// Render enters configuration mode once, sets every description and
// leaves; the rollback restores the current descriptions of m.
func (c Change) Render(m Model) (change.Script, error) {
	if err := c.Validate(); err != nil {
		return change.Script{}, err
	}
	if err := c.Eligible(m); err != nil {
		return change.Script{}, err
	}
	s := c.syntax
	do := []string{s.Enter}
	undo := []string{s.Enter}
	for _, it := range c.Items {
		port := m.Ports[c.names.Key(it.Interface)]
		name := port.Name
		do = append(do, s.block(name, s.Set+it.Description)...)
		if port.Description == "" {
			undo = append(undo, s.block(name, s.Clear)...)
		} else {
			undo = append(undo, s.block(name, s.Set+port.Description)...)
		}
	}
	return change.Script{
		Commands: change.Commands(append(do, s.Leave)...),
		Rollback: change.Commands(append(undo, s.Leave)...),
	}, nil
}

// Preserved rejects changes to neighbor evidence or to unrelated ports.
func (c Change) Preserved(before, after Model) error {
	if before.Platform != after.Platform || len(before.Ports) != len(after.Ports) || NeighborFingerprint(before.Neighbors) != NeighborFingerprint(after.Neighbors) {
		return fmt.Errorf("%w: topology changed", ErrInvalid)
	}
	mine := map[string]bool{}
	for _, it := range c.Items {
		mine[c.names.Key(it.Interface)] = true
	}
	other := maps.Clone(before.Ports)
	maps.DeleteFunc(other, func(k string, _ Port) bool { return mine[k] })
	for k, p := range other {
		if q, ok := after.Ports[k]; !ok || q != p {
			return fmt.Errorf("%w: unrelated port changed", ErrInvalid)
		}
	}
	return nil
}
