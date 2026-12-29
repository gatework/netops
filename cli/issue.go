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

// FlagIssue reports known flag names and fixed reasons, never user-supplied
// values or the spelling of an unknown flag.
func FlagIssue(err error) (term.Issue, bool) {
	invalidValue, _ := errors.AsType[*pflag.InvalidValueError](err)
	missingValue, _ := errors.AsType[*pflag.ValueRequiredError](err)
	unknown, _ := errors.AsType[*pflag.NotExistError](err)
	switch {
	case invalidValue != nil:
		return term.Issue{Code: "invalid_arguments", Field: invalidValue.GetFlag().Name, Reason: "invalid_value"}, true
	case missingValue != nil:
		return term.Issue{Code: "invalid_arguments", Field: missingValue.GetFlag().Name, Reason: "required"}, true
	case unknown != nil:
		return term.Issue{Code: "invalid_arguments", Reason: "unknown_field"}, true
	}
	return term.Issue{}, false
}

func configurationIssue(output *term.CommandOutput, err error) term.Issue {
	field, _ := errors.AsType[bootstrap.FieldError](err)
	issue := term.Issue{Code: "invalid_config", Field: string(field)}
	if cmd := bootstrap.InitCommand(err); cmd != "" {
		output.SetInitCommand(cmd)
		issue.Reason = "initialization_required"
	} else if field == "layout_version" {
		issue.Reason = "migration_required"
	}
	return issue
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
		issue, labeled = FlagIssue(err)
	}
	if labeled && issue.Code == "invalid_config" && bootstrap.InitCommand(err) != "" {
		issue = configurationIssue(output, err)
	}
	if !labeled {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			issue.Code = "timeout"
		case errors.Is(err, context.Canceled):
			issue.Code = "interrupted"
		case errors.Is(err, bootstrap.ErrConfig):
			issue = configurationIssue(output, err)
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
	if machine, preview := outputFlags(cmd, args); machine {
		schema = variantSchema(cmd, preview)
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
	machine, _ := outputFlags(cmd, args)
	return machine
}

func outputFlags(cmd *cobra.Command, args []string) (machine, preview bool) {
	if !cmd.DisableFlagParsing && cmd.Annotations[parsedFlags] == "true" {
		selected, _ := cmd.Flags().GetBool("json")
		format, _ := cmd.Flags().GetString("format")
		preview, _ = cmd.Flags().GetBool("dry-run")
		return selected || format == "json", preview
	}
	// An unknown flag can stop parsing before --json. Use Cobra to identify
	// the command, then inspect output switches and known arities.
	if cmd == cmd.Root() {
		if selected, _, err := cmd.Find(args); err == nil && selected != nil {
			cmd = selected
		}
	}
	return unparsedOutputFlags(cmd, args)
}

func unparsedOutputFlags(cmd *cobra.Command, args []string) (machine, preview bool) {
	var selected, format bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		key, value, hasValue := strings.Cut(arg, "=")
		switch key {
		case "--json", "--dry-run":
			if !hasValue && consumesValue(cmd, key) {
				i++
				continue
			}
			enabled := true
			if hasValue {
				parsed, err := strconv.ParseBool(value)
				if err != nil {
					continue
				}
				enabled = parsed
			}
			if key == "--json" {
				selected = enabled
			} else {
				preview = enabled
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
	return selected || format, preview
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
