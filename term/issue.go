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

func (o *CommandOutput) writeFailure(exit int) error {
	doc := struct {
		outcome

		Schema    string    `json:"schema"`
		Generated time.Time `json:"generated"`
		Result    any       `json:"result"`
	}{outcome: documentOutcome(OutcomeStatus(exit), exit, nil), Schema: o.schema, Generated: time.Now().UTC()}
	doc.Issues = []map[string]any{o.failureIssue(exit)}
	return encodeJSON(o.dst, doc)
}

// Diagnostic supplies the safe machine diagnostic or the caller's normal text message.
func (o *CommandOutput) Diagnostic(exit int, fallback string) string {
	if public, ok := o.FailureDiagnostic(exit); ok {
		return public
	}
	return fallback
}
