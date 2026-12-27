package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/v2/evidence"

	"github.com/gatework/netops/v2/cache"
)

// ErrNoData marks a valid request for unavailable evidence.
var ErrNoData = errors.New("证据不可用")

// ValidateSnapshotID checks an explicit replay reference before loading any resources.
func ValidateSnapshotID(id string) error {
	if !evidence.Digest(id).Valid() {
		return fmt.Errorf("%w: 快照 ID 需要 64 位小写十六进制摘要，请用 cache import 导入目录或用 snapshot list 查看 ID", ErrUsage)
	}
	return nil
}

// ReadOptions holds the operator's choice of network, targets and freshness.
type ReadOptions struct {
	Environment     string
	Select, Exclude []string
	Live, Offline   bool
}

// Bind registers read options on commands which can consume device evidence.
func (o *ReadOptions) Bind(cmd *cobra.Command) {
	o.bind(cmd, cmd.Flags())
}

// BindPersistent makes the same read contract available to a whole command tree.
func (o *ReadOptions) BindPersistent(cmd *cobra.Command) {
	o.bind(cmd, cmd.PersistentFlags())
}

// Mode returns the selected cache policy.
func (o *ReadOptions) Mode() cache.Mode {
	if o.Offline {
		return cache.ModeOffline
	}
	if o.Live {
		return cache.ModeLive
	}
	return cache.ModeOffline
}

func (o *ReadOptions) bind(cmd *cobra.Command, f *pflag.FlagSet) {
	f.StringVar(&o.Environment, "environment", "", "设备清单与缓存所属环境")
	f.StringArrayVar(&o.Select, "select", nil, "设备选择器，可重复")
	f.StringArrayVar(&o.Exclude, "exclude", nil, "排除设备，与 --select 同语法")
	f.BoolVar(&o.Live, "live", false, "仅使用本次联机读取的证据")
	f.BoolVar(&o.Offline, "offline", false, "只读取本地证据")
	cmd.MarkFlagsMutuallyExclusive("live", "offline")
}
