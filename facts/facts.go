package facts

import (
	"errors"
	"strings"

	"github.com/gatework/netops/v2/device"
)

// ErrUnrecognized reports output that is not this platform's facts.
var ErrUnrecognized = errors.New("facts: unrecognized output")

// Facts is what a device reports. A field the platform does not print is
// empty; Version is always set.
type Facts struct {
	Hostname string `json:"hostname,omitempty"`
	Model    string `json:"model,omitempty"`
	Serial   string `json:"serial,omitempty"`
	Version  string `json:"version"`
	Uptime   string `json:"uptime,omitempty"`
}

// Probe is a sequence of read commands and the decoder for their bodies.
type Probe struct {
	Commands []string
	Decode   func(outputs []string) (Facts, error)
}

// Parse requires one body for each command and a recognized version.
func (p Probe) Parse(outputs []string) (Facts, error) {
	if p.Decode == nil || len(p.Commands) == 0 || len(outputs) != len(p.Commands) {
		return Facts{}, ErrUnrecognized
	}
	f, err := p.Decode(outputs)
	if err != nil || strings.TrimSpace(f.Version) == "" {
		return Facts{}, ErrUnrecognized
	}
	return f, nil
}

// Mismatch is an inventory attribute the device contradicts.
type Mismatch struct {
	Field     string `json:"field"` // "name", "model" or "version"
	Inventory string `json:"inventory"`
	Device    string `json:"device"`
}

// Compare lists where d's inventory record disagrees with f. Attributes
// either side leaves empty are not compared; comparison ignores case, and
// a model matches when one names the other ("S6850-56HF" in
// "H3C S6850-56HF").
func Compare(d device.Device, f Facts) []Mismatch {
	var out []Mismatch
	check := func(name, inv, dev string, same func(a, b string) bool) {
		if inv != "" && dev != "" && !same(strings.ToLower(inv), strings.ToLower(dev)) {
			out = append(out, Mismatch{Field: name, Inventory: inv, Device: dev})
		}
	}
	eq := func(a, b string) bool { return a == b }
	contains := func(a, b string) bool { return strings.Contains(a, b) || strings.Contains(b, a) }
	check("name", d.Name, f.Hostname, eq)
	check("model", d.Model, f.Model, contains)
	check("version", d.Version, f.Version, contains)
	return out
}
