package environment

import (
	"time"

	"github.com/gatework/netops/v2/evidence"
)

// Observations selects the final response per command, as Capture.Output does.
// A later failure supersedes an earlier success in the same attested collection
// member. The domain chooses the relevant commands. Observation IDs always
// use original output positions, even for repeated commands.
func (m *Member) Observations(collection string, commands []string) evidence.ObservedDevice {
	d := evidence.ObservedDevice{DeviceKey: m.Receipt.DeviceKey(), Name: m.Device.Name, Management: m.Device.Mgmt.String(), Evidence: []string{}}
	last := make(map[string]int, len(commands))
	for _, cmd := range commands {
		last[cmd] = -1
	}
	for i, o := range m.Capture.Outputs {
		if _, ok := last[o.Command]; ok {
			last[o.Command] = i
		}
	}
	missing := false
	for i, o := range m.Capture.Outputs {
		if pos, ok := last[o.Command]; !ok || i != pos || !o.OK() {
			continue
		}
		d.Evidence = append(d.Evidence, ObservationID(collection, d.DeviceKey, i))
		at := o.RecordedAt
		if at.IsZero() {
			missing = true
			continue
		}
		if d.FirstObservedAt.IsZero() || at.Before(d.FirstObservedAt) {
			d.FirstObservedAt = at
		}
		if at.After(d.ObservedAt) {
			d.ObservedAt = at
		}
	}
	if missing {
		d.FirstObservedAt = time.Time{}
	}
	return d
}
