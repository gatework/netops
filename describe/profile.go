package describe

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/iface"
	"github.com/gatework/netops/v2/neighbor"
)

var (
	// ErrUnsupported reports a platform without description support.
	ErrUnsupported = errors.New("describe: unsupported platform")
	// ErrParse reports configuration output that cannot be read.
	ErrParse = errors.New("describe: unrecognized configuration")
)

// Port is one configured interface.
type Port struct {
	Name        string `json:"name"` // as configured, used in commands
	Description string `json:"description,omitempty"`
}

// Model is what the change works on: the neighbors and the configured
// ports of one device, ports keyed by Names.Key.
type Model struct {
	Platform  string              `json:"platform"`
	Neighbors []neighbor.Neighbor `json:"neighbors"`
	Ports     map[string]Port     `json:"ports"`
	Names     iface.Names         `json:"-"`
	Syntax    Syntax              `json:"-"`
}

// Fingerprint binds the descriptions and the discovery evidence they depend
// on. Changing the order of observations does not invalidate the plan.
func Fingerprint(m Model) evidence.Digest {
	h := evidence.NewHasher("netops/describe/v2").String("platform", m.Platform)
	for _, k := range slices.Sorted(maps.Keys(m.Ports)) {
		p := m.Ports[k]
		h.Strings("port", []string{k, p.Name, p.Description})
	}
	return h.String("neighbors", string(NeighborFingerprint(m.Neighbors))).Sum()
}

// NeighborFingerprint compares a multiset of adjacencies. The field order
// distinguishes a remote system from its interface, and duplicates matter.
func NeighborFingerprint(ns []neighbor.Neighbor) evidence.Digest {
	rows := make([]string, 0, len(ns))
	for _, n := range ns {
		h := evidence.NewHasher("netops/describe/adjacency/v1")
		h.String("local", n.LocalPort).String("system", n.System).String("port", n.Port)
		h.String("chassis", n.ChassisID).String("protocol", string(n.Protocol))
		rows = append(rows, string(h.Sum()))
	}
	slices.Sort(rows)
	return evidence.NewHasher("netops/describe/neighbors/v1").Strings("rows", rows).Sum()
}

// Syntax is a platform's configuration grammar for descriptions.
type Syntax struct {
	Enter, Leave string // enter and leave configuration mode
	Interface    string // prefix of the interface selection command
	Exit         string // leave interface view
	Set          string // prefix of "description <text>"
	Clear        string // removes the description
}

func (s Syntax) block(name string, lines ...string) []string {
	return append(append([]string{s.Interface + name}, lines...), s.Exit)
}

// Profile is the description support of one platform.
type Profile struct {
	Platform  string
	Neighbors neighbor.Probe
	// Config is the read command of the running configuration.
	Config string
	Names  iface.Names
	Ports  func(ctx context.Context, text string) (map[string]Port, error)
	// Empty syntax makes a profile read-only.
	Syntax Syntax
}

// Writable reports whether the profile can render description changes.
func (p Profile) Writable() bool { return p.Syntax.writable() }

func (s Syntax) writable() bool {
	return s.Enter != "" && s.Leave != "" && s.Interface != "" && s.Exit != "" && s.Set != "" && s.Clear != ""
}

// Commands returns the read commands a Model needs, in order.
func (p Profile) Commands() []string { return []string{p.Neighbors.Command, p.Config} }

// Read builds the model from the response bodies of Commands.
func (p Profile) Read(ctx context.Context, neighbors, configuration string) (Model, error) {
	if p.Ports == nil || p.Platform == "" || p.Config == "" || p.Neighbors.Command == "" {
		return Model{}, ErrUnsupported
	}
	ns, err := p.Neighbors.Parse(neighbors)
	if err != nil {
		return Model{}, err
	}
	ports, err := p.Ports(ctx, configuration)
	if err != nil {
		return Model{}, err
	}
	return Model{Platform: p.Platform, Neighbors: ns, Ports: ports, Names: p.Names, Syntax: p.Syntax}, nil
}

// FromCapture builds the model from a capture of Commands. A failed
// command is an error.
func (p Profile) FromCapture(ctx context.Context, c capture.Capture) (Model, error) {
	bodies := make([]string, 0, 2)
	for _, cmd := range p.Commands() {
		o, ok := c.Answer(cmd)
		if !ok {
			return Model{}, fmt.Errorf("describe: %s: no successful output for %q", p.Platform, cmd)
		}
		lines, err := o.Body(ctx, nil)
		if err != nil {
			return Model{}, err
		}
		texts := make([]string, len(lines))
		for i, l := range lines {
			texts[i] = l.Text
		}
		bodies = append(bodies, strings.Join(texts, "\n"))
	}
	return p.Read(ctx, bodies[0], bodies[1])
}
