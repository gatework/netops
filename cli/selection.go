package cli

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/v2/device"
)

// DeviceSelector reads the positive and negative device selection flags of cmd.
// Both are evaluated against inventory identities before any device connection.
func DeviceSelector(cmd *cobra.Command) (device.Selector, error) {
	flags := cmd.Flags()
	var include, exclude []string
	for name, values := range map[string]*[]string{"select": &include, "exclude": &exclude} {
		if flag := flags.Lookup(name); flag != nil {
			v, ok := flag.Value.(pflag.SliceValue)
			if !ok {
				return device.Selector{}, fmt.Errorf("%w: --%s 需要可重复的选择条件", ErrUsage, name)
			}
			*values = v.GetSlice()
			if flag.Changed && len(*values) == 0 {
				return device.Selector{}, fmt.Errorf("%w: --%s 需要指定设备范围", ErrUsage, name)
			}
		}
	}
	s, err := device.ParseSelection(include, exclude)
	if err != nil {
		return device.Selector{}, fmt.Errorf("%w: %w", ErrUsage, err)
	}
	return s, nil
}

// Pair an existing device selector with an exclusion of the same flag scope.
func selectionFlags(flags *pflag.FlagSet) {
	if selectFlag := flags.Lookup("select"); selectFlag != nil && flags.Lookup("exclude") == nil {
		selectFlag.Usage = "纳入设备，可重复（名称、IP、网段、IP 范围、hostname=、vendor=、model=、site=、role=、label:键=值）"
		flags.StringArray("exclude", nil, "排除设备，与 --select 同语法，命中任一排除条件即跳过")
	}
}
