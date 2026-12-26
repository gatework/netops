// Package journal keeps reviewed plans, approvals, device execution records
// and audit events in a private journal.sqlite database. Each state change
// commits with its event. Repeated records do not duplicate events or
// overwrite newer states. Attempts isolate invocations of the same plan.
// A disagreement between the receipt and its last event is a storage error.
// Only ErrNotFound indicates that neither side exists for a device.
//
// Plan envelopes may include sensitive commands. Keep the database private.
// Execution records and audit events must contain only redacted commands,
// safe identifiers and failure codes. The caller owns each returned Journal
// or Attempt and must close it after its last operation.
package journal
