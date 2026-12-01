package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/term"
)

// CollectionFlags binds a query's acquisition options. A collect command passes
// nil for collect because acquisition is already explicit in the command name.
func CollectionFlags(flags *pflag.FlagSet, collect *bool, maxAge *time.Duration) {
	if collect != nil {
		flags.BoolVar(collect, "collect", false, "先采集选定设备，再使用本次证据分析")
	}
	flags.DurationVar(maxAge, "max-age", 0, "采集时可复用完整证据的最大年龄（例如 10m，默认重新采集）")
}

// ValidateCollection rejects reuse without an explicit acquisition request.
func ValidateCollection(collect bool, maxAge time.Duration) error {
	if maxAge < 0 || !collect && maxAge != 0 {
		return fmt.Errorf("%w: --max-age 需要显式采集，且不能为负数", ErrUsage)
	}
	return nil
}

// Outcome applies the shared result precedence after successful argument validation.
func Outcome(incomplete, thresholdHit bool) int {
	switch {
	case incomplete:
		return term.ExitError
	case thresholdHit:
		return term.ExitFindings
	default:
		return term.ExitOK
	}
}

// RetiredCommand explains a migration before settings, credentials or device I/O.
func RetiredCommand(name, replacement string) *cobra.Command {
	return &cobra.Command{Use: name, Hidden: true, DisableFlagParsing: true,
		Args: func(cmd *cobra.Command, _ []string) error {
			return fmt.Errorf("%w: %s 已迁移，请使用 %s", ErrUsage, cmd.CommandPath(), replacement)
		},
		Run: func(*cobra.Command, []string) {},
	}
}

func flagError(cmd *cobra.Command, err error) error {
	if missing, ok := errors.AsType[*pflag.NotExistError](err); ok {
		name := missing.GetSpecifiedName()
		var hint string
		switch name {
		case "online", "refresh", "live":
			hint = "请使用 --collect"
		case "offline":
			hint = "直接运行查询即可读取已有证据"
		case "cache", "cache-dir", "backup-dir", "directory":
			hint = "请使用 --collection-dir"
			if name == "backup-dir" && cmd.Name() == "import" && cmd.HasParent() && cmd.Parent().Name() == "snapshot" {
				hint = "请使用 " + cmd.CommandPath() + " DIR"
			}
		case "host", "device", "controller":
			hint = "请使用 --select"
		case "workers":
			hint = "请使用 --parallel"
		case "excel":
			hint = "请使用 --export"
		default:
			return fmt.Errorf("%w: 未知参数 --%s，请查看 %s --help", ErrUsage, term.SingleLine(name), cmd.CommandPath())
		}
		return fmt.Errorf("%w: --%s 已移除，%s", ErrUsage, name, hint)
	}
	return fmt.Errorf("%w: 参数值无效，请查看 %s --help", ErrUsage, cmd.CommandPath())
}
