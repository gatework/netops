// Package ops composes the netops packages into the operations a tool
// offers: batch collection, cache-aware refresh, configuration backup and
// comparison, compliance, and governed, waved deployment with health gates,
// checkpoints and independently approved recovery. Deploy never attempts
// rollback. Execute mode requires Authorize, Governance and Leases before
// opening any device. NewRollback binds a recovery to a confirmed receipt. Rollback
// rechecks authorization, approval, lease and live state before restoration.
//
// The package depends on ports (Dialer, Session, Snapshots, Archive,
// Probes, apply.Journal), never on transports or files. A tool wires the
// adapters (connector, store/snapshot, store/archive, store/journal) in its
// own bootstrap and supplies the domain parts: the model type, how to read
// it from a session and how to judge its health.
package ops
