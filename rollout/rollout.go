package rollout

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/gatework/netops/v2/device"
)

// ErrInvalid reports an invalid strategy.
var ErrInvalid = errors.New("rollout: invalid strategy")

// Strategy configures Schedule.
type Strategy struct {
	// Canary is the number of devices changed in the first, dedicated
	// waves. All wave constraints still apply. Zero disables it.
	Canary int
	// WaveSize is the maximum devices per wave; 0 means 4.
	WaveSize int
	// Tiers orders roles; devices of unlisted roles come last, by role.
	Tiers []string
	// Partition keeps devices with different keys in different waves, such
	// as func(d) string { return d.Site }. Nil puts everyone in one
	// partition.
	Partition func(device.Device) string
	// AntiAffinity returns a key shared by devices that must not change
	// together; "" means none.
	AntiAffinity func(device.Device) string
	// MaxFailures is how many failed or uncertain devices the rollout
	// tolerates before stopping; 0 stops at the first.
	MaxFailures int
}

// Wave is a set of devices changed concurrently.
type Wave struct {
	Index   int             `json:"index"`
	Label   string          `json:"label"`
	Devices []device.Device `json:"devices"`
}

// Schedule returns the waves for devices. The result is deterministic.
func Schedule(devices []device.Device, s Strategy) ([]Wave, error) {
	if s.WaveSize == 0 {
		s.WaveSize = 4
	}
	if s.WaveSize < 1 || s.Canary < 0 || s.MaxFailures < 0 {
		return nil, ErrInvalid
	}
	partition := s.Partition
	if partition == nil {
		partition = func(device.Device) string { return "" }
	}
	sorted := make([]device.Device, len(devices))
	for i, d := range devices {
		if err := d.Validate(); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		sorted[i] = d.Clone()
	}
	slices.SortStableFunc(sorted, func(a, b device.Device) int {
		return cmp.Or(compareTier(s.Tiers, a.Role, b.Role), cmp.Compare(partition(a), partition(b)), device.Compare(a, b))
	})
	var waves []Wave
	add := func(label string, ds []device.Device) {
		waves = append(waves, Wave{Index: len(waves) + 1, Label: label, Devices: ds})
	}
	canaries := s.Canary
	for len(sorted) > 0 {
		role, part := sorted[0].Role, partition(sorted[0])
		end := 1
		for end < len(sorted) && sorted[end].Role == role && partition(sorted[end]) == part {
			end++
		}
		group := sorted[:end:end]
		sorted = sorted[end:]
		groupLabel := label(role, part)
		for len(group) > 0 {
			size, name := s.WaveSize, groupLabel
			if canaries > 0 {
				size, name = min(canaries, size), "canary"
			}
			var wave []device.Device
			wave, group = pack(group, size, s.AntiAffinity)
			add(name, wave)
			canaries = max(0, canaries-len(wave))
		}
	}
	return waves, Validate(waves, s.AntiAffinity)
}

// pack takes up to n devices in order without repeating an affinity key
// and compacts the remainder in the private, sorted group.
func pack(ds []device.Device, n int, affinity func(device.Device) string) (taken, rest []device.Device) {
	n = min(n, len(ds))
	if affinity == nil {
		return ds[:n:n], ds[n:]
	}
	taken = make([]device.Device, 0, n)
	rest = ds[:0]
	keys := map[string]bool{}
	for i, d := range ds {
		if len(taken) == n {
			if len(rest) == 0 {
				return taken, ds[i:]
			}
			return taken, append(rest, ds[i:]...)
		}
		k := affinity(d)
		if k != "" && keys[k] {
			rest = append(rest, d)
			continue
		}
		taken = append(taken, d)
		if k != "" {
			keys[k] = true
		}
	}
	return taken, rest
}

func label(role, part string) string {
	switch {
	case role == "" && part == "":
		return "devices"
	case part == "":
		return role
	case role == "":
		return part
	}
	return role + " " + part
}

func compareTier(tiers []string, a, b string) int {
	rank := func(r string) int {
		if i := slices.Index(tiers, r); i >= 0 {
			return i
		}
		return len(tiers)
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a, b))
}

// Validate checks that one-based waves are ordered and nonempty,
// that no wave holds two devices with one affinity key and
// that no device appears twice.
func Validate(waves []Wave, affinity func(device.Device) string) error {
	seen := map[string]bool{}
	for i, w := range waves {
		if w.Index != i+1 || len(w.Devices) == 0 {
			return fmt.Errorf("%w: empty or out-of-order wave %d", ErrInvalid, w.Index)
		}
		keys := map[string]bool{}
		for _, d := range w.Devices {
			if seen[d.ID] {
				return fmt.Errorf("%w: device %s scheduled twice", ErrInvalid, d.ID)
			}
			seen[d.ID] = true
			if affinity == nil {
				continue
			}
			if k := affinity(d); k != "" {
				if keys[k] {
					return fmt.Errorf("%w: wave %d changes two devices of %s", ErrInvalid, w.Index, k)
				}
				keys[k] = true
			}
		}
	}
	return nil
}

// Tracker applies the stop policy as waves finish. It is not safe for
// concurrent use.
type Tracker struct {
	maxFailures int
	failures    int
	stopped     bool
}

// NewTracker returns a tracker for s.
func NewTracker(s Strategy) *Tracker { return &Tracker{maxFailures: s.MaxFailures} }

// Finish records the number of devices of a wave that did not succeed and
// reports whether the rollout may continue.
func (t *Tracker) Finish(failed int) bool {
	t.failures += failed
	if failed > 0 && t.failures > t.maxFailures {
		t.stopped = true
	}
	return !t.stopped
}

// Stopped reports whether the rollout halted.
func (t *Tracker) Stopped() bool { return t.stopped }

// Failures returns the failures counted so far.
func (t *Tracker) Failures() int { return t.failures }
