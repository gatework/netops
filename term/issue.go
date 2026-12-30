package term

import (
	"errors"
	"time"
)

// Issue records a stable reason and a declared field. It never contains rejected input.
type Issue struct {
	Code   string `json:"code"`
	Field  string `json:"field,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type issueError struct {
	error
	issue Issue
}

func (e *issueError) Unwrap() error { return e.error }

// ArgumentIssue returns safe validation metadata independently of the term API version.
func (e *issueError) ArgumentIssue() (field, reason string) { return e.issue.Field, e.issue.Reason }

// WithIssue annotates a cause using constants from the caller's contract.
func WithIssue(err error, issue Issue) error {
	if err == nil {
		return nil
	}
	return &issueError{error: err, issue: issue}
}

// IssueOf extracts the public diagnostic without revealing an error's text.
func IssueOf(err error) (Issue, bool) {
	e, ok := errors.AsType[*issueError](err)
	if !ok {
		return Issue{}, false
	}
	return e.issue, true
}

// Failure records the canonical schema and cause for an invocation in machine mode.
// Finish emits the failure only if no document or text was already written.
func (o *CommandOutput) Failure(schema string, issue Issue) {
	o.schema, o.issue = schema, issue
}

// SetInitCommand attaches a validated managed environment to the startup hint.
func (o *CommandOutput) SetInitCommand(command string) { o.initCommand = command }

// SetReadHint attaches a public, copyable, read-only follow-up to a local CLI
// failure. Linked callers must project authorized operation arguments instead.
func (o *CommandOutput) SetReadHint(command string) { o.failureRead = command }

// FailureDiagnostic returns only public contract tokens when the invocation has
// an unreported machine-mode error. Callers can keep their normal text diagnostics otherwise.
func (o *CommandOutput) FailureDiagnostic(exit int) (string, bool) {
	if o.schema == "" {
		return "", false
	}
	issue := o.publicIssue(exit)
	message := issue.Code
	if issue.Field != "" {
		message += " (" + issue.Field + ")"
	}
	if issue.Reason != "" {
		message += ": " + issue.Reason
	}
	return message, true
}
func (o *CommandOutput) publicIssue(exit int) Issue {
	issue := o.issue
	if issue.Code == "" {
		switch exit {
		case ExitUsage:
			issue.Code = "invalid_arguments"
		case ExitInterrupted:
			issue.Code = "interrupted"
		default:
			issue.Code = "operation_failed"
		}
	}
	return issue
}
func (o *CommandOutput) failureIssue(exit int) map[string]any {
	issue := o.publicIssue(exit)
	d := map[string]any{"code": issue.Code, "exit_code": exit}
	if issue.Field != "" {
		d["field"] = issue.Field
	}
	if issue.Reason != "" {
		d["reason"] = issue.Reason
	}
	return d
}

func (o *CommandOutput) failureStatus(exit int) string {
	status := OutcomeStatus(exit)
	if exit == ExitError {
		status = "failed"
	}
	if o.issue.Code == "permission_denied" {
		status = "denied"
	}
	return status
}

func (o *CommandOutput) writeFailure(exit int, actions ...map[string]any) error {
	status := o.final
	doc := OperationDocument("", o.request, map[string]any{"schema": o.schema, "generated": time.Now().UTC(), "status": status, "result": nil, "evidence": []any{}, "issues": []map[string]any{o.failureIssue(exit)}, "next_actions": []any{}})
	if len(actions) == 0 && o.issue.Code == "invalid_config" {
		switch o.issue.Reason {
		case "initialization_required":
			actions = []map[string]any{{"command": o.initCommand, "effect": "local_write"}}
		case "migration_required":
			actions = []map[string]any{{"command": "netops settings migrate --from-config DIR --dry-run", "effect": "read"}}
		default:
			actions = []map[string]any{{"command": "netops settings doctor --json", "effect": "read"}}
		}
	}
	if len(actions) == 0 && o.failureRead != "" && exit == ExitError && status != "denied" {
		actions = []map[string]any{{"command": o.failureRead, "effect": "read"}}
	}
	if len(actions) > 0 {
		doc["next_actions"] = actions
	}
	return WriteOutcome(o.dst, doc)
}

// Diagnostic supplies the safe machine diagnostic or the caller's normal text message.
func (o *CommandOutput) Diagnostic(exit int, fallback string) string {
	if public, ok := o.FailureDiagnostic(exit); ok {
		return public
	}
	if o.initCommand != "" && o.issue.Reason == "initialization_required" {
		return "缺少项目配置，请运行 " + o.initCommand
	}
	return fallback
}
