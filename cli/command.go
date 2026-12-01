package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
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

func configureCommand(cmd *cobra.Command, run *Invocation) {
	selectionFlags(cmd.PersistentFlags())
	selectionFlags(cmd.Flags())
	cmd.InitDefaultHelpFlag()
	if flag := cmd.Flags().Lookup("help"); flag != nil {
		flag.Usage = "查看帮助"
	}
	if cmd.HasSubCommands() && !cmd.Runnable() {
		cmd.Args = cobra.NoArgs
		cmd.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
	}
	validate := cmd.Args
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		run.command = cmd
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
	if err := cmd.ValidateFlagGroups(); err != nil {
		return fmt.Errorf("%w: %w", ErrUsage, err)
	}
	flags := cmd.Flags()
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
