package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/v2/term"
)

// ErrUsage identifies an invalid command or incompatible output options.
var ErrUsage = errors.New("命令用法错误")

// Configure applies the common argument and format contract to a complete tree.
// Call it once after registering application commands and before execution.
func Configure(root *cobra.Command) *Invocation {
	run := new(Invocation)
	if root.PersistentFlags().Lookup("env-file") == nil {
		root.PersistentFlags().String("env-file", "", "凭据文件")
	}
	FormatFlags(root.PersistentFlags())
	root.SetFlagErrorFunc(flagError)
	configureHelp(root)
	configureCommand(root, run)
	configureVersion(root)
	return run
}

// FormatFlags binds the common output options on the root persistent flag set.
// It preserves options already bound by the application.
func FormatFlags(flags *pflag.FlagSet) {
	if flags.Lookup("format") == nil {
		flags.String("format", "", "输出格式（text、json，其他格式见子命令帮助）")
	}
	if flags.Lookup("json") == nil {
		flags.Bool("json", false, "输出 JSON")
	}
}

// HelpGroup binds a branch whose only action is to display its children.
// The command catalog can distinguish it from a runnable dispatcher.
func HelpGroup(cmd *cobra.Command) {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}
	cmd.Annotations[helpGroup] = "true"
	cmd.Args = cobra.NoArgs
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
}

func configureCommand(cmd *cobra.Command, run *Invocation) {
	describeFlags(cmd.PersistentFlags())
	describeFlags(cmd.Flags())
	initHelpFlag(cmd)
	if cmd.HasSubCommands() && !cmd.Runnable() {
		HelpGroup(cmd)
	}
	validate := cmd.Args
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		run.command = cmd
		// Cobra only invokes Args once all flags are successfully parsed.
		if cmd.Annotations == nil {
			cmd.Annotations = make(map[string]string)
		}
		cmd.Annotations[parsedFlags] = "true"
		// Capture the operation before argument validation and pre-run hooks.
		// ConfigureFailure runs only on normal return from Cobra.
		if w, ok := cmd.OutOrStdout().(*OutputWriter); ok {
			if o, ok := w.out.(*term.CommandOutput); ok {
				o.BindCommand(resultSchema(cmd), MachineOutput(cmd, nil))
			}
		}
		if validate != nil {
			if err := validate(cmd, args); err != nil {
				if errors.Is(err, ErrUsage) {
					return err
				}
				return fmt.Errorf("%w: %w", ErrUsage, err)
			}
		}
		return validateFlags(cmd)
	}
	for _, child := range cmd.Commands() {
		configureCommand(child, run)
	}
}

func validateFlags(cmd *cobra.Command) error {
	if err := validateInheritedFlags(cmd); err != nil {
		return err
	}
	if err := cmd.ValidateFlagGroups(); err != nil {
		return fmt.Errorf("%w: %w", ErrUsage, err)
	}
	flags := cmd.Flags()
	if flags.Changed("environment") && flags.Lookup("environment").Value.String() == "" {
		return WithIssue(fmt.Errorf("%w: --environment 不能为空", ErrUsage), "environment", "required")
	}
	if flags.Changed("select") || flags.Changed("exclude") {
		if _, err := DeviceSelector(cmd); err != nil {
			return err
		}
	}
	if flags.Changed("parallel") {
		n, err := flags.GetInt("parallel")
		if err != nil || n < 1 {
			return fmt.Errorf("%w: --parallel 必须大于 0", ErrUsage)
		}
	}
	if flags.Changed("max-age") && flags.Lookup("collect") != nil {
		collect, _ := flags.GetBool("collect")
		if !collect {
			return fmt.Errorf("%w: --max-age 需要 --collect", ErrUsage)
		}
	}
	return ValidateFormat(cmd)
}

// ValidateFormat checks --format against --json before a command runs. A JSON
// format selection sets the command's existing --json option. Subcommands may
// validate additional formats when they declare their own --format flag.
func ValidateFormat(cmd *cobra.Command) error {
	flags := cmd.Flags()
	if !flags.Changed("format") {
		return nil
	}
	format, err := flags.GetString("format")
	if err != nil {
		return err
	}
	asJSON, _ := flags.GetBool("json")
	if flags.Changed("json") && asJSON != (format == "json") {
		return fmt.Errorf("%w: --format 与 --json 冲突", ErrUsage)
	}
	if format == "json" {
		return flags.Set("json", "true")
	}
	if format != "text" && cmd.Flag("format") == cmd.Root().PersistentFlags().Lookup("format") {
		return fmt.Errorf("%w: 不支持的输出格式 %q", ErrUsage, format)
	}
	return nil
}

// describeFlags gives shared flags the same meaning and spelling in every help page.
func describeFlags(f *pflag.FlagSet) {
	selectionFlags(f)
	for name, usage := range commonFlagUsage {
		if flag := f.Lookup(name); flag != nil {
			flag.Usage = usage
		}
	}
}

var commonFlagUsage = map[string]string{
	"select":      "纳入设备，可重复（名称、IP、网段、IP 范围、hostname=、vendor=、model=、site=、role=、label:键=值）",
	"exclude":     "排除设备，与 --select 同语法，匹配任一条件即跳过",
	"settings":    "读取指定的工具设置 YAML 文件",
	"no-settings": "仅跳过可选模块设置，保留环境配置与凭据",
	"environment": "选择设备清单和缓存所属的环境",
	"env-file":    "从指定文件读取设备凭据",
	"snapshot":    "读取已导入的固定快照 ID",
	"live":        "联机读取本次查询所需的设备数据",
	"offline":     "仅从本地读取，缺少数据时报告缺项",
	"json":        "以 JSON 输出，等同于 --format json",
	"parallel":    "最多同时处理的设备数",
}
