package bootstrap

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

// RetentionDays requires a whole number of days. YAML otherwise silently
// truncates fractional numbers into shorter retention windows.
type RetentionDays int

// UnmarshalYAML rejects non-integer retention values before conversion.
func (d *RetentionDays) UnmarshalYAML(node *yaml.Node) error {
	if node.ShortTag() != "!!int" {
		return ErrConfig
	}
	return node.Decode((*int)(d))
}

// HistorySettings limits retention for ordinary observations in one environment.
// Missing fields inherit defaults independently. Explicit zero is invalid.
type HistorySettings struct {
	ConfigVersions *RetentionDays `yaml:"config_versions,omitempty" json:"config_versions,omitempty"`
	FullDays       *RetentionDays `yaml:"full_days,omitempty" json:"full_days,omitempty"`
	DailyDays      *RetentionDays `yaml:"daily_days,omitempty" json:"daily_days,omitempty"`
}

// Days returns the full window and the inclusive daily retention horizon.
// Neither value authorizes a prune.
func (h HistorySettings) Days() (full, daily int, err error) {
	if h.Versions() < 1 {
		return 0, 0, fmt.Errorf("%w: history.config_versions must be positive", ErrConfig)
	}
	full, daily = DefaultFullDays, DefaultDailyDays
	if h.FullDays != nil {
		full = int(*h.FullDays)
	}
	if h.DailyDays != nil {
		daily = int(*h.DailyDays)
	}
	if full < 1 || daily < full || daily > 36500 {
		return 0, 0, fmt.Errorf("%w: require 1 <= history.full_days <= history.daily_days <= 36500", ErrConfig)
	}
	return full, daily, nil
}

// Versions includes the current successful configuration.
func (h HistorySettings) Versions() int {
	return int(first(RetentionDays(DefaultConfigVersions), h.ConfigVersions))
}
