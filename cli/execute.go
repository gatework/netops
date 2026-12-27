package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/term"
)

// Execute runs a configured command tree once. Help is subject to the same
// path and writer checks as normal output, including when Cobra handles -h.
func Execute(ctx context.Context, root *cobra.Command) (*cobra.Command, error) {
	output, _ := root.OutOrStdout().(*term.CommandOutput)
	if output != nil {
		output.SetRequestID(term.RequestID(ctx))
	}
	out := CheckedWriter(root.OutOrStdout())
	root.SetOut(out)
	var helpErr error
	root.SetHelpFunc(func(cmd *cobra.Command, _ []string) {
		// Cobra short-circuits on --help before validating positional
		// arguments. A group with no positional operand needs a real child.
		if cmd.HasSubCommands() && cmd.Use == cmd.Name() && cmd.Flags().NArg() > 0 {
			helpErr = fmt.Errorf("%w: 未知帮助主题 %s %s", ErrUsage, cmd.CommandPath(), term.SingleLine(cmd.Flags().Arg(0)))
			return
		}
		description := strings.TrimSpace(cmd.Long)
		if description == "" {
			description = cmd.Short
		}
		if machineHelp(cmd) {
			SetResultSchema(cmd, cmd.Root().Name()+".help.v1")
			helpErr = writeHelp(out, cmd, description)
			return
		}
		if description != "" {
			if _, err := fmt.Fprintln(out, description+"\n"); err != nil {
				helpErr = err
				return
			}
		}
		helpErr = usage.Execute(out, cmd)
	})
	// A panic prevents Cobra from returning its selected command. The
	// argument hook has already bound the safe operation name in that case.
	var cmd *cobra.Command
	defer func() {
		if cmd == nil {
			if output != nil {
				id, _ := output.Correlation()
				recordCommand(ctx, id, output)
			}
			return
		}
		id := resultSchema(cmd)
		if i := strings.LastIndex(id, ".v"); i > 0 {
			id = id[:i]
		}
		recordCommand(ctx, id, output)
	}()
	var err error
	cmd, err = root.ExecuteContextC(ctx)
	if writeErr := out.Err(); writeErr != nil {
		return cmd, fmt.Errorf("写入标准输出失败: %w", writeErr)
	}
	return cmd, errors.Join(err, helpErr)
}

// ExitCode maps common errors after domain-specific results have been handled.
func ExitCode(err error) int {
	switch {
	case err == nil:
		return term.ExitOK
	case errors.Is(err, context.Canceled):
		return term.ExitInterrupted
	case errors.Is(err, ErrUsage), errors.Is(err, bootstrap.ErrConfig):
		return term.ExitUsage
	default:
		return term.ExitError
	}
}
