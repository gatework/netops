package term

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// OutcomeStatus maps a CLI exit code to the status of its completed operation.
func OutcomeStatus(exit int) string {
	switch exit {
	case ExitOK:
		return "ok"
	case ExitError:
		return "partial"
	case ExitUsage:
		return "invalid"
	case ExitFindings:
		return "findings"
	case ExitUndecided:
		return "needs_review"
	case ExitInterrupted:
		return "interrupted"
	default:
		return "failed"
	}
}

type outcome struct {
	Status      string           `json:"status"`
	Evidence    any              `json:"evidence"`
	Issues      []map[string]any `json:"issues"`
	NextActions []map[string]any `json:"next_actions"`
}

func documentOutcome(status string, exit int, freshness any) outcome {
	o := outcome{Status: status, Evidence: freshness, Issues: []map[string]any{}, NextActions: []map[string]any{}}
	if o.Evidence == nil {
		o.Evidence = []any{}
	}
	if status != "ok" && status != "unreported" {
		o.Issues = append(o.Issues, map[string]any{"code": status, "exit_code": exit})
	}
	if data, ok := freshness.(map[string]any); ok {
		if a, ok := data["next_action"].(map[string]any); ok {
			o.NextActions = append(o.NextActions, a)
		}
	}
	return o
}

// CommandOutput forwards text and defers a single result document. Finish adds
// its status once the CLI has mapped domain findings or errors to an exit code.
type CommandOutput struct {
	dst         io.Writer
	pending     *Document
	request     string
	command     string
	reported    string
	final       string
	lost        bool
	sent        bool
	schema      string
	issue       Issue
	initCommand string
	failureRead string
	wrote       bool
}

// NewCommandOutput wraps stdout for one invocation.
func NewCommandOutput(dst io.Writer) *CommandOutput {
	return &CommandOutput{dst: dst, request: rand.Text()}
}

func (o *CommandOutput) Write(p []byte) (int, error) {
	if o.pending != nil {
		return 0, errors.New("term: mixed text and result output")
	}
	if o.dst == nil {
		return 0, io.ErrClosedPipe
	}
	n, err := o.dst.Write(p)
	if n != len(p) && err == nil {
		err = io.ErrShortWrite
	}
	o.lost = o.lost || err != nil
	o.wrote = o.wrote || n > 0
	return n, err
}

// ReportStatus retains an explicit domain outcome for a text-only command.
func (o *CommandOutput) ReportStatus(status string) {
	if slices.Contains(Statuses(), status) {
		o.reported = status
	}
}

// FinalStatus returns the execution status independently of delivery.
func (o *CommandOutput) FinalStatus() string { return o.final }

// DeliveryFailed reports an incomplete or failed write to stdout.
func (o *CommandOutput) DeliveryFailed() bool { return o.lost }

// WriteOutcome forwards a complete aggregate document and remembers its public status.
func (o *CommandOutput) WriteOutcome(doc map[string]any) error {
	if o.pending != nil || o.wrote {
		return errors.New("term: multiple result documents in one command")
	}
	if o.dst == nil {
		return io.ErrClosedPipe
	}
	err := WriteOutcome(o.dst, doc)
	if !errors.Is(err, ErrResultLimit) && !errors.Is(err, ErrResultEncoding) {
		o.wrote = true
		if status, _ := doc["status"].(string); slices.Contains(Statuses(), status) {
			o.final = status
		}
		o.lost = err != nil
	}
	return err
}

// MarkSent preserves an uncertain exit when a completed reply cannot be delivered.
func (o *CommandOutput) MarkSent() { o.sent = true }

// BindCommand records only the trusted command name and output mode before
// application code executes. It does not publish or buffer any result.
func (o *CommandOutput) BindCommand(schema string, machine bool) {
	o.command = schema
	if machine {
		o.schema = schema
	}
}

// Correlation identifies the operation without exposing any arguments or
// pending data. It is safe to report after an aborted execution.
func (o *CommandOutput) Correlation() (operation, requestID string) {
	operation = o.command
	if operation == "" {
		operation = o.schema
	}
	if i := strings.LastIndex(operation, ".v"); i > 0 {
		operation = operation[:i]
	}
	if operation == "" {
		operation = "cli"
	}
	return operation, o.request
}

// Abort discards an unfinished document, including any untrusted provider data.
func (o *CommandOutput) Abort() {
	o.pending = nil
	o.reported = ""
	o.issue = Issue{Code: "internal_error"}
	o.failureRead = ""
}

// Finish writes the operation outcome. An output failure also fails the command.
func (o *CommandOutput) Finish(code *int) {
	if o.pending == nil {
		if o.final == "" {
			o.final = o.failureStatus(*code)
			if o.reported != "" && ExitStatus(o.reported) == *code {
				o.final = o.reported
			} else if o.wrote && o.issue.Code == "" && !o.lost {
				o.final = OutcomeStatus(*code)
			}
		}
		if *code != ExitOK && o.schema != "" && !o.wrote && o.dst != nil {
			if err := o.writeFailure(*code); err != nil {
				o.lost = true
				*code = ExitError
			}
			o.wrote = true
		}
		return
	}
	d := o.pending
	o.pending = nil
	status := OutcomeStatus(*code)
	if *code == ExitOK && o.reported != "" {
		status = o.reported
		if status == "unknown" {
			status = "partial"
		}
		*code = ExitStatus(status)
	}
	o.final = status
	outcome := documentOutcome(status, *code, d.Freshness)
	if o.issue.Code != "" && *code != ExitOK {
		outcome.Issues = []map[string]any{o.failureIssue(*code)}
	}
	doc := OperationDocument("", o.request, map[string]any{"schema": d.Schema, "generated": d.Generated, "status": outcome.Status, "result": d.Result, "evidence": outcome.Evidence, "issues": outcome.Issues, "next_actions": outcome.NextActions})
	if d.Freshness != nil {
		doc["freshness"] = d.Freshness
	}
	if err := WriteOutcome(o.dst, doc); err != nil {
		o.finishFailure(code, d, err)
	}
}

// SetRequestID associates the result with its outer invocation.
func (o *CommandOutput) SetRequestID(id string) {
	if id != "" {
		o.request = id
	}
}

// WriteDocument holds a single document until its final status is known.
func (o *CommandOutput) WriteDocument(d Document) error {
	if o.pending != nil || o.wrote {
		return errors.New("term: multiple result documents in one command")
	}
	if o.dst == nil {
		return io.ErrClosedPipe
	}
	o.pending = &d
	if result, ok := d.Result.(interface{ ResultStatus() string }); ok {
		switch status := result.ResultStatus(); status {
		case "partial", "unknown", "findings", "needs_review":
			o.reported = status
		}
	}
	return nil
}

// Only errors known to occur before delivery permit a diagnostic document.
func (o *CommandOutput) finishFailure(code *int, d *Document, err error) {
	o.lost = true
	*code = ExitError
	if o.sent || o.final == "needs_review" {
		*code = ExitUndecided
	}
	switch {
	case errors.Is(err, ErrResultLimit):
		o.issue = Issue{Code: "limit_exceeded"}
	case errors.Is(err, ErrResultEncoding):
		o.issue = Issue{Code: "invalid_result"}
	default:
		return
	}
	o.schema = d.Schema
	o.final = o.failureStatus(*code)
	if next, ok := d.Result.(interface{ ResultLimitAction() map[string]any }); ok && errors.Is(err, ErrResultLimit) && !o.sent {
		o.lost = o.writeFailure(*code, next.ResultLimitAction()) != nil
		return
	}
	o.lost = o.writeFailure(*code) != nil
}

func writeBytes(w io.Writer, b []byte) error {
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return fmt.Errorf("term: result output: %w", err)
	}
	return nil
}

func encodeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("term: %w", err)
	}
	return nil
}
