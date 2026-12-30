// Package patrol presents authorized, offline inspections without owning domain rules.
package patrol

import (
	"context"
	"time"

	"github.com/gatework/netops/v2/bootstrap"
)

// Query is resolved once per invocation. Before/After are immutable module-native IDs.
// For an unverified latest observation they are empty and the source must not infer a change.
type Query struct {
	SubjectKey                                 string // Optional scope of a single review, never an authorization grant.
	Review                                     bool   // Include domain evidence for the read-only review projection.
	Environment, Module, Before, After, Region string
	Layout                                     bootstrap.Env
	Profile                                    *bootstrap.Environment
	Path                                       string // environment.sqlite
	Now                                        time.Time
	Scheduled                                  bool // Before and After came from regular schedule receipts
	BeforeRound, AfterRound                    Round
	Assistant                                  bool // operator surface, apply the module's MCP projection
}

// Source returns all observable findings and gaps. Pagination happens after ranking.
type Source func(context.Context, Query) (Report, error)

// Round identifies the artifacts committed by a single scheduled execution.
type Round struct {
	Job         string    `json:"job"`
	Scope       string    `json:"scope"`
	At          time.Time `json:"at"`
	State       string    `json:"state"`
	Environment string    `json:"environment"`
	Finished    time.Time `json:"finished_at,omitzero"`
	Coverage    string    `json:"coverage,omitempty"`
	Members     int       `json:"members,omitempty"`
	Dimensions  []string  `json:"dimensions,omitempty"`
	Collection  string    `json:"collection_id,omitempty"`
	Ledger      string    `json:"ledger_batch,omitempty"`
	Snapshot    string    `json:"snapshot_id,omitempty"`
}

// Report covers the requested scope. Checked counts inspected objects, not findings.
type Report struct {
	Coverage map[string]int `json:"-"` // Optional domain coverage counters, review only.
	// CheckCounts records all original decisions, even when the page only shows changes.
	CheckCounts map[string]int `json:"check_counts,omitempty"`
	Module      string         `json:"module"`
	Before      string         `json:"before,omitempty"`
	After       string         `json:"after,omitempty"`
	Source      string         `json:"source"`
	Selection   string         `json:"selection,omitempty"`
	ObservedAt  time.Time      `json:"observed_at,omitzero"`
	Checked     int            `json:"checked"`
	Comparable  bool           `json:"comparable"`
	Gaps        []string       `json:"gaps"`
	Items       []Item         `json:"items"`
}

// Item is a projected, terminal-safe issue. No raw captures, command text or credentials.
type Item struct {
	// Internal projection metadata. Identity must not contain display labels or secrets.
	Identity     string        `json:"-"`
	ServiceScope string        `json:"-"` // Exact target including the service context, never inferred from a label.
	RemediatedAt time.Time     `json:"-"` // Latest confirmed corrective action for this target.
	Verification *Verification `json:"-"`
	Unobserved   bool          `json:"-"`
	Layer        string        `json:"-"` // configuration or runtime
	ObservedAt   time.Time     `json:"-"`
	Gaps         []string      `json:"-"`
	Verify       []string      `json:"-"` // Human verification instructions only.
	Dimensions   []string      `json:"-"` // Required dimensions for regular rounds.

	CheckStatus string   `json:"check_status,omitempty"`
	Reason      string   `json:"reason_code,omitempty"`
	DeviceKey   string   `json:"device_key,omitempty"`
	ObjectKey   string   `json:"object_key,omitempty"`
	PatrolRef   string   `json:"patrol_ref,omitempty"`
	Module      string   `json:"module"`
	Region      string   `json:"region,omitempty"`
	Subject     string   `json:"subject"`
	Rule        string   `json:"rule"`
	Severity    string   `json:"severity"` // critical, high, medium, low, info
	Status      string   `json:"status"`   // fail, unknown, difference, pass
	Change      string   `json:"change"`   // new, persistent, worse, improved, resolved, incomparable, unchanged
	Summary     string   `json:"summary"`
	Impact      int      `json:"impact,omitempty"`
	Unit        string   `json:"unit,omitempty"`
	Evidence    []string `json:"evidence,omitempty"`
	Next        string   `json:"next,omitempty"` // read-only operation ID for authorized follow-up
}
