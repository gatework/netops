package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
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
	root.PersistentFlags().String("format", "", "输出格式（text、json，其他格式见子命令帮助）")
	configureHelp(root)
	configureCommand(root, run)
	return run
}

func configureCommand(cmd *cobra.Command, run *Invocation) {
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
				return fmt.Errorf("%w: %w", ErrUsage, err)
			}
		}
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
	for _, child := range cmd.Commands() {
		configureCommand(child, run)
	}
}
