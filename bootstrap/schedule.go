package bootstrap

import (
	"time"

	"github.com/gatework/netops/v2/device"
)

// DefaultScheduleTimeout bounds an individual scheduled invocation.
const DefaultScheduleTimeout = 20 * time.Minute

// ScheduleSettings is the installation switch. Periods are independent of
// freshness and have no effect on ordinary queries.
type ScheduleSettings struct {
	SchedulePeriods `yaml:",inline"`

	Enabled bool `yaml:"enabled,omitempty"`
}

// SchedulePeriods uses nil to inherit and an explicit zero to skip a class.
type SchedulePeriods struct {
	Fast          *time.Duration `yaml:"fast,omitempty"`
	Runtime       *time.Duration `yaml:"runtime,omitempty"`
	RunningConfig *time.Duration `yaml:"running_config,omitempty"`
	Timeout       *time.Duration `yaml:"timeout,omitempty"`
	Offset        *time.Duration `yaml:"offset,omitempty"`
}

// ModuleSchedule scopes a single collector in environment.yml.
// Enabling a project never grants implicit access to the entire inventory.
type ModuleSchedule struct {
	SchedulePeriods `yaml:",inline"`

	Enabled bool     `yaml:"enabled,omitempty"`
	All     bool     `yaml:"all,omitempty"`
	Select  []string `yaml:"select,omitempty"`
}

func (p SchedulePeriods) validate() error {
	for _, v := range []*time.Duration{p.Fast, p.Runtime, p.RunningConfig} {
		if v != nil && (*v < 0 || *v > 365*24*time.Hour || *v%time.Minute != 0) {
			return FieldError("schedule.period")
		}
	}
	if p.Timeout != nil && (*p.Timeout <= 0 || *p.Timeout > 24*time.Hour) {
		return FieldError("schedule.timeout")
	}
	if p.Offset != nil && (*p.Offset < 0 || *p.Offset >= 24*time.Hour || *p.Offset%time.Second != 0) {
		return FieldError("schedule.offset")
	}
	return nil
}

func (m ModuleSchedule) validate(name string) error {
	if m.All && len(m.Select) > 0 || m.Enabled && !m.All && len(m.Select) == 0 {
		return FieldError("collect.modules.schedule.select")
	}
	// Validate with the collector's grammar before accepting an environment,
	// including schedules that an operator has temporarily disabled.
	if _, err := device.ParseSelection(m.Select, nil); err != nil {
		return FieldError("collect.modules.schedule.select")
	}
	if name != "fabric" && name != "swtele" && name != "wireless" && (m.Fast != nil && *m.Fast != 0 || m.Runtime != nil && *m.Runtime != 0) {
		return FieldError("collect.modules.schedule.runtime")
	}
	return m.SchedulePeriods.validate()
}

// Schedule returns the project's independent opt-in gate.
func (e Environment) Schedule() ScheduleSettings { return e.root.Schedule }
