package cli

import (
	"context"
	"errors"
	"io/fs"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/term"
)

// WithIssue marks a rejected caller field using a public reason, without including its value.
func WithIssue(err error, field, reason string) error {
	return term.WithIssue(err, term.Issue{Code: "invalid_arguments", Field: field, Reason: reason})
}

// ConfigureFailure retains safe details for a machine-mode early exit. Call after
// Cobra returns and before the existing deferred CommandOutput.Finish.
func ConfigureFailure(output *term.CommandOutput, cmd *cobra.Command, args []string, err error) {
	if cmd != nil && cmd.Context() != nil && cmd.Context().Err() != nil {
		err = cmd.Context().Err()
	}
	if cmd == nil || err == nil {
		return
	}
	issue, labeled := term.IssueOf(err)
	if !labeled {
		invalidValue, _ := errors.AsType[*pflag.InvalidValueError](err)
		missingValue, _ := errors.AsType[*pflag.ValueRequiredError](err)
		unknown, _ := errors.AsType[*pflag.NotExistError](err)
		switch {
		case invalidValue != nil:
			issue = term.Issue{Code: "invalid_arguments", Field: invalidValue.GetFlag().Name, Reason: "invalid_value"}
		case missingValue != nil:
			issue = term.Issue{Code: "invalid_arguments", Field: missingValue.GetFlag().Name, Reason: "required"}
		case unknown != nil:
			issue = term.Issue{Code: "invalid_arguments", Reason: "unknown_field"}
		case errors.Is(err, context.DeadlineExceeded):
			issue.Code = "timeout"
		case errors.Is(err, context.Canceled):
			issue.Code = "interrupted"
		case errors.Is(err, bootstrap.ErrConfig):
			issue.Code = "invalid_config"
		case errors.Is(err, ErrUsage):
			issue.Code = "invalid_arguments"
		case errors.Is(err, ErrNoData):
			issue.Code = "evidence_unavailable"
		case errors.Is(err, fs.ErrNotExist):
			issue.Code = "not_found"
		case errors.Is(err, fs.ErrPermission):
			issue.Code = "access_denied"
		}
	}
	schema := ""
	if MachineOutput(cmd, args) {
		schema = resultSchema(cmd)
	}
	output.Failure(schema, issue)
	if reported, ok := errors.AsType[interface {
		error
		ResultStatus() string
	}](err); ok {
		output.ReportStatus(reported.ResultStatus())
	}
}

const parsedFlags = "gatework.dev/flags-parsed"

// MachineOutput reads the actual final flag values once parsing completes.
// Conflicting --format and --json requests are usage errors. Report such
// errors as JSON when either final option requests JSON.
func MachineOutput(cmd *cobra.Command, args []string) bool {
	if !cmd.DisableFlagParsing && cmd.Annotations[parsedFlags] == "true" {
		selected, _ := cmd.Flags().GetBool("json")
		format, _ := cmd.Flags().GetString("format")
		return selected || format == "json"
	}
	// An unknown flag can stop parsing before --json. Use Cobra to identify
	// the command, then inspect only the format switches and known arities.
	if cmd == cmd.Root() {
		if selected, _, err := cmd.Find(args); err == nil && selected != nil {
			cmd = selected
		}
	}
	var selected, format bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		key, value, hasValue := strings.Cut(arg, "=")
		switch key {
		case "--json":
			if !hasValue {
				selected = true
			} else if b, err := strconv.ParseBool(value); err == nil {
				selected = b
			}
		case "--format":
			if !hasValue && i+1 < len(args) {
				i++
				value = args[i]
			}
			format = value == "json"
		default:
			if !hasValue && consumesValue(cmd, key) {
				i++
			}
		}
	}
	return selected || format
}

func consumesValue(cmd *cobra.Command, key string) bool {
	if name, ok := strings.CutPrefix(key, "--"); ok {
		f := cmd.Flag(name)
		return f != nil && f.NoOptDefVal == ""
	}
	if len(key) == 2 && key[0] == '-' {
		for _, flags := range []*pflag.FlagSet{cmd.Flags(), cmd.InheritedFlags(), cmd.PersistentFlags()} {
			if f := flags.ShorthandLookup(key[1:]); f != nil {
				return f.NoOptDefVal == ""
			}
		}
	}
	return false
}
