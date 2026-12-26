// Package apply runs one reviewed change with a durable intent journal.
//
// Begin persists planned before the caller opens a session. Execute performs
// a live precheck, sends each reviewed command at most once and verifies the
// result. Finalize settles the receipt after the session closes. If a device
// operation may have been sent, a later failure is uncertain. No device
// operation is retried, replayed or automatically rolled back.
package apply
