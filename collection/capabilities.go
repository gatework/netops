package collection

import (
	"errors"
	"fmt"
	"time"

	"github.com/gatework/netops/v2/evidence"
)

// Capability describes a dimension independently of vendor probe syntax.
// Optional dimensions are never added to raw requests automatically.
type Capability struct {
	ID           evidence.Dimension   `json:"id"`
	Requires     []evidence.Dimension `json:"requires,omitempty"`
	Optional     []evidence.Dimension `json:"optional,omitempty"`
	DefaultTTL   time.Duration        `json:"default_ttl_ns,omitempty"`
	SupportsLive bool                 `json:"supports_live"`
}

// ResolveDimensions expands required dependencies once, before their consumers.
// The catalog is validated even if the requested subset is small. A nil request
// means all declared dimensions. An explicit empty request is invalid.
func ResolveDimensions(catalog []Capability, requested []evidence.Dimension) ([]evidence.Dimension, error) {
	if len(catalog) == 0 || requested != nil && len(requested) == 0 {
		return nil, errors.New("collection: empty capability selection")
	}
	byID, err := capabilitiesByID(catalog)
	if err != nil {
		return nil, err
	}
	visiting := make(map[evidence.Dimension]bool)
	var order []evidence.Dimension
	var visit func(evidence.Dimension) error
	visit = func(id evidence.Dimension) error {
		if active, seen := visiting[id]; seen {
			if active {
				return fmt.Errorf("collection: cyclic dependency %q", id)
			}
			return nil
		}
		c, ok := byID[id]
		if !ok {
			return fmt.Errorf("collection: unknown dimension %q", id)
		}
		visiting[id] = true
		for _, dep := range c.Requires {
			if err := visit(dep); err != nil {
				return err
			}
		}
		for _, dep := range c.Optional {
			if _, ok := byID[dep]; !ok || dep == id {
				return fmt.Errorf("collection: invalid optional dimension %q", dep)
			}
		}
		visiting[id] = false
		order = append(order, id)
		return nil
	}
	for _, id := range requested {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	count := len(order)
	for _, c := range catalog {
		if err := visit(c.ID); err != nil {
			return nil, err
		}
	}
	if requested != nil {
		order = order[:count:count]
	}
	return order, nil
}

func capabilitiesByID(catalog []Capability) (map[evidence.Dimension]Capability, error) {
	byID := make(map[evidence.Dimension]Capability, len(catalog))
	for _, c := range catalog {
		if c.ID == "" || byID[c.ID].ID != "" || c.DefaultTTL < 0 {
			return nil, fmt.Errorf("collection: invalid capability %q", c.ID)
		}
		byID[c.ID] = c
	}
	return byID, nil
}
