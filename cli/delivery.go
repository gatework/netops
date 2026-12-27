package cli

import (
	"encoding/json"
	"io"

	"github.com/gatework/netops/v2/term"
)

// Delivery owns a single command's output, including the final JSON footer.
// Create one per invocation and defer Finish with the named exit code.
type Delivery struct {
	Output  *term.CommandOutput
	writer  *OutputWriter
	diag    io.Writer
	sent    bool
	attempt string
}

// NewDelivery detects failed and short writes even in legacy text renderers.
func NewDelivery(out, diag io.Writer) *Delivery {
	w := CheckedWriter(out)
	return &Delivery{Output: term.NewCommandOutput(w), writer: w, diag: diag}
}

// Sent records a durable attempt whose result must be checked before retry.
// Only the generated attempt ID is safe to use here.
func (d *Delivery) Sent(attempt string) {
	if d != nil {
		d.sent = true
		d.Output.MarkSent()
		d.attempt = attempt
	}
}

// WasSent reports whether an execution reached a device.
func (d *Delivery) WasSent() bool { return d != nil && d.sent }

// Err reports the first output failure.
func (d *Delivery) Err() error { return d.writer.Err() }

// Finish preserves an uncertain execution even if the last write also fails.
func (d *Delivery) Finish(code *int) {
	if recover() != nil {
		d.Output.Abort()
		*code = term.ExitError
		if d.sent {
			*code = term.ExitUndecided
		}
		if d.diag != nil {
			operation, id := d.Output.Correlation()
			_ = json.NewEncoder(d.diag).Encode(map[string]string{"code": "internal_error", "operation": operation, "request_id": id})
		}
	}
	// Earlier text failures are visible to the renderer. Deferred JSON
	// delivery happens only here, after all command diagnostics have run.
	alreadyFailed := d.Err() != nil
	uncertain := *code == term.ExitUndecided
	d.Output.Finish(code)
	lost := d.Err() != nil || d.Output.DeliveryFailed()
	if lost && !alreadyFailed && !d.sent && d.diag != nil {
		_ = term.Printf(d.diag, "operation_failed\n")
	}
	switch {
	case uncertain || lost && d.sent:
		*code = term.ExitUndecided
		if lost && d.sent && d.diag != nil {
			_ = term.Printf(d.diag, "回执输出失败，请先复核执行 ID %s，勿重复下发\n", term.SingleLine(d.attempt))
		}
	case lost:
		*code = term.ExitError
	}
}
