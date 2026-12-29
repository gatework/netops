package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/v2/term"
)

// CollectionFlags binds a query's acquisition options. A collect command passes
// nil for collect because acquisition is already explicit in the command name.
func CollectionFlags(flags *pflag.FlagSet, collect *bool, maxAge *time.Duration) {
	if collect != nil {
		flags.BoolVar(collect, "collect", false, "先采集选定设备，再使用本次证据分析")
	}
	flags.DurationVar(maxAge, "max-age", 0, "采集时可复用完整证据的最大年龄（例如 10m，显式 0 强制采集，省略时遵循刷新配置）")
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

func flagError(cmd *cobra.Command, err error) error {
	if missing, ok := errors.AsType[*pflag.NotExistError](err); ok {
		name := missing.GetSpecifiedName()
		return WithIssue(fmt.Errorf("%w: 未知参数 --%s，请查看 %s --help", ErrUsage, term.SingleLine(name), cmd.CommandPath()), "", "unknown_field")
	}
	cause := fmt.Errorf("%w: 参数值无效，请查看 %s --help", ErrUsage, cmd.CommandPath())
	if f, ok := errors.AsType[*pflag.InvalidValueError](err); ok {
		return WithIssue(cause, f.GetFlag().Name, "invalid_value")
	}
	if f, ok := errors.AsType[*pflag.ValueRequiredError](err); ok {
		return WithIssue(cause, f.GetFlag().Name, "required")
	}
	return WithIssue(cause, "", "invalid_value")
}

// KindFlag selects a class of evidence. A dimension is already a narrower,
// provider-specific request. Combining both would silently widen the scope.
func KindFlag(c *cobra.Command) {
	c.Flags().String("kind", "", "采集范围 runtime、running-config 或 both，省略时采用模块默认组合")
}

// CollectionKind validates explicit options before opening any resources.
func CollectionKind(c *cobra.Command) (string, error) {
	flags := c.Flags()
	if flags.Changed("parallel") {
		n, err := flags.GetInt("parallel")
		if err != nil || n < 1 || n > 500 {
			return "", WithIssue(ErrUsage, "parallel", "invalid_value")
		}
	}
	if !flags.Changed("kind") {
		return "", nil
	}
	if flags.Changed("dimension") {
		return "", WithIssue(ErrUsage, "kind", "conflicting_dimension")
	}
	kind, _ := flags.GetString("kind")
	switch kind {
	case "runtime", "running-config", "both":
		return kind, nil
	}
	return "", WithIssue(ErrUsage, "kind", "invalid_value")
}
