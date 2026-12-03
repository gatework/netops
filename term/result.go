package term

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// OutcomeStatus maps a CLI exit code to the status of its completed operation.
func OutcomeStatus(exit int) string {
	switch exit {
	case ExitOK:
		return "ok"
	case ExitError:
		return "incomplete"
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

// CommandOutput forwards text and streams a single result document. Finish adds
// its status once the CLI has mapped domain findings or errors to an exit code.
type CommandOutput struct {
	dst       io.Writer
	pending   bool
	freshness any
	reported  string
	schema    string
	issue     Issue
	wrote     bool
}

// NewCommandOutput wraps stdout for one invocation.
func NewCommandOutput(dst io.Writer) *CommandOutput { return &CommandOutput{dst: dst} }

func (o *CommandOutput) Write(p []byte) (int, error) {
	if o.pending {
		return 0, errors.New("term: mixed text and result output")
	}
	if o.dst == nil {
		return 0, io.ErrClosedPipe
	}
	n, err := o.dst.Write(p)
	o.wrote = o.wrote || n > 0
	return n, err
}

// Finish writes the operation outcome. An output failure also fails the command.
func (o *CommandOutput) Finish(code *int) {
	if !o.pending {
		if *code != ExitOK && o.schema != "" && !o.wrote && o.dst != nil {
			if err := o.writeFailure(*code); err != nil {
				*code = ExitError
			}
			o.wrote = true
		}
		return
	}
	o.pending = false
	var footer bytes.Buffer
	status := OutcomeStatus(*code)
	if *code == ExitOK && o.reported != "" {
		status = o.reported
	}
	outcome := documentOutcome(status, *code, o.freshness)
	if o.issue.Code != "" && *code != ExitOK {
		outcome.Issues = []map[string]any{o.failureIssue(*code)}
	}
	err := encodeJSON(&footer, outcome)
	if err == nil {
		b := footer.Bytes()
		b[0] = ','
		err = writeBytes(o.dst, b)
	}
	if err != nil {
		*code = ExitError
	}
}

// WriteDocument starts a structured result. Finish completes it with the final exit status.
func (o *CommandOutput) WriteDocument(d Document) error {
	if o.pending {
		return errors.New("term: multiple result documents in one command")
	}
	if o.dst == nil {
		return io.ErrClosedPipe
	}
	var prefix bytes.Buffer
	if err := encodeJSON(&prefix, d); err != nil {
		return err
	}
	b := bytes.TrimSpace(prefix.Bytes())
	// Document is a JSON object. The closing brace follows its result value.
	if err := writeBytes(o.dst, bytes.TrimRight(b[:len(b)-1], "\n\r\t ")); err != nil {
		return err
	}
	o.pending, o.freshness = true, d.Freshness
	if result, ok := d.Result.(interface{ ResultStatus() string }); ok {
		switch status := result.ResultStatus(); status {
		case "partial", "unknown", "findings", "needs_review":
			o.reported = status
		}
	}
	return nil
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
