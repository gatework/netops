package cli

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/bootstrap"
	"github.com/gatework/netops/term"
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
	if cmd == nil || err == nil || !machineOutput(cmd, args) {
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
	output.Failure(resultSchema(cmd), issue)
}

// Cobra may reject a flag before parsing a later --json. Respect the positional
// terminator and flags consuming a separate value when checking the requested format.
func machineOutput(cmd *cobra.Command, args []string) bool {
	selected := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch arg {
		case "--json", "--json=true", "--format=json":
			selected = true
		case "--json=false", "--format=text":
			selected = false
		case "--format":
			if i+1 < len(args) {
				i++
				selected = args[i] == "json"
			}
		default:
			if strings.HasPrefix(arg, "--") && !strings.Contains(arg, "=") {
				if f := cmd.Flag(strings.TrimPrefix(arg, "--")); f != nil && f.NoOptDefVal == "" {
					i++
				}
			}
		}
	}
	return selected
}
