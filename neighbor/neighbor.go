package neighbor

import (
	"errors"
	"regexp"
	"strings"

	"github.com/gatework/netops/v2/iface"
)

// ErrParse reports output a probe cannot account for completely.
var ErrParse = errors.New("neighbor: unrecognized output")

// Protocol is the discovery protocol of an adjacency.
type Protocol string

// Discovery protocols.
const (
	LLDP Protocol = "lldp"
	CDP  Protocol = "cdp"
)

// Neighbor is one adjacency seen on a local port.
type Neighbor struct {
	LocalPort string   `json:"local_port"`
	System    string   `json:"system"` // the neighbor's advertised system name
	Port      string   `json:"port"`   // the neighbor's advertised port
	ChassisID string   `json:"chassis_id,omitempty"`
	Protocol  Protocol `json:"protocol"`
}

var unknown = regexp.MustCompile(`(?i)^(?:-+|n/?a|unknown|none|null|not\s+(?:available|advertised))?$`)

// Issue codes of an adjacency whose identity is not usable.
const (
	IssueUnknownSystem = "unknown_neighbor_name"
	IssueUnknownPort   = "unknown_neighbor_interface"
)

// Issue returns why the neighbor's identity cannot be trusted, or "".
func (n Neighbor) Issue() string {
	switch {
	case unknown.MatchString(strings.TrimSpace(n.System)):
		return IssueUnknownSystem
	case unknown.MatchString(strings.TrimSpace(n.Port)):
		return IssueUnknownPort
	}
	return ""
}

// ByLocalPort groups neighbors by the comparison key of their local port,
// keeping the input order within each group.
func ByLocalPort(ns []Neighbor, names iface.Names) map[string][]Neighbor {
	out := map[string][]Neighbor{}
	for _, n := range ns {
		k := names.Key(n.LocalPort)
		out[k] = append(out[k], n)
	}
	return out
}

// Probe declares a discovery command and independent record counter.
// Count returns a negative value on unrecognized output. Empty results
// require affirmative evidence that the table is empty.
type Probe struct {
	Command  string
	Protocol Protocol
	Decode   func(output string) ([]Neighbor, error)
	Count    func(output string) (records int, empty bool)
}

// Parse rejects unrecognized output and incomplete records.
func (p Probe) Parse(output string) ([]Neighbor, error) {
	if p.Count == nil || p.Decode == nil || (p.Protocol != CDP && p.Protocol != LLDP) {
		return nil, ErrParse
	}
	want, empty := p.Count(output)
	if want < 0 || want == 0 && !empty {
		return nil, ErrParse
	}
	ns, err := p.Decode(output)
	if err != nil || len(ns) != want {
		return nil, ErrParse
	}
	for i := range ns {
		if strings.TrimSpace(ns[i].LocalPort) == "" {
			return nil, ErrParse
		}
		ns[i].Protocol = p.Protocol
	}
	return ns, nil
}
