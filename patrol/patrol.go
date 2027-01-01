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
	basis                                             string
	decisionAt                                        time.Time
	SubjectKey                                        string // Optional scope of a single review, never an authorization grant.
	Review                                            bool   // Include domain evidence for the read-only review projection.
	Environment, Module, Before, After, Region, Focus string
	Filtered                                          bool // Keep historical context separate from filtered findings.
	Layout                                            bootstrap.Env
	Profile                                           *bootstrap.Environment
	Path                                              string // environment.sqlite
	Now                                               time.Time
	Scheduled                                         bool // Before and After came from regular schedule receipts
	BeforeRound, AfterRound                           Round
	Assistant                                         bool // operator surface, apply the module's MCP projection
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
	newer []Round // Confirmed later receipts in other cadences, outside this comparison.
	// Link can enrich this source only after the other sources have passed
	// authorization and published a validated regular receipt.
	Link  func(context.Context, map[string]Round, *Report) error `json:"-"`
	round Round

	Breakdown           []Count        `json:"breakdown,omitempty"`
	ObservationCoverage *Coverage      `json:"coverage,omitempty"`
	NextAction          *NextAction    `json:"next_action,omitempty"`
	Coverage            map[string]int `json:"-"` // Optional domain coverage counters, review only.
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

// Count is a domain-specific observation total within the assessed batch.
// These totals do not contribute to the number or severity of findings.
type Count struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Value int    `json:"value"`
}

// History describes observations, never a confirmed outage or recovery.
type History struct {
	Kind    string    `json:"kind"`
	Samples int       `json:"samples"`
	Changes int       `json:"changes"`
	First   time.Time `json:"first_observed_at,omitzero"`
	Last    time.Time `json:"last_observed_at,omitzero"`
}

// Item is a projected, terminal-safe issue. No raw captures, command text or credentials.
type Item struct {
	basis string
	// DecisionInputs represents normalized criteria outside the archived observations.
	// It may contain private facts, so it never enters the wire projection directly.
	DecisionInputs   string       `json:"-"`
	EvaluatedAt      time.Time    `json:"-"` // The actual evaluation instant for scheduled rules.
	DecisionMode     string       `json:"decision_mode,omitempty"`
	reviewKey        string       // Scoped only after a unique identity and an actual pair have been verified.
	HistoryDeviceKey string       `json:"-"`
	HistoryObjectKey string       `json:"-"`
	Topics           []string     `json:"-"`
	Assessment       *History     `json:"assessment,omitempty"`
	Confirmation     string       `json:"confirmation,omitempty"`
	NextAction       *NextAction  `json:"next_action,omitempty"`
	Correlation      *Correlation `json:"-"`
	Event            *Event       `json:"event,omitempty"`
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

// NextAction identifies one read-only operation, never an instruction to run it.
// Its arguments are replayable within the same authorization and environment.
// The domain supplies the trusted CLI route separately from the wire fields.
type NextAction struct {
	Operation string            `json:"operation"`
	Purpose   string            `json:"purpose"`
	Arguments map[string]string `json:"arguments"`
	Route     []string          `json:"-"`
}

// Coverage separates the evaluated scope from the last attempt, which may
// have failed or covered only a subset. Counts are always authorization-local.
type Coverage struct {
	NextAction *NextAction `json:"next_action,omitempty"`
	Unit       string      `json:"unit"`
	Selected   int         `json:"selected"`
	Members    int         `json:"members"`
	Latest     *Attempt    `json:"latest,omitempty"`
	Reference  *Reference  `json:"reference,omitempty"`
}

// Attempt describes a publication, not the time of any individual observation.
type Attempt struct {
	ID      string    `json:"id"`
	At      time.Time `json:"at,omitzero"`
	Members int       `json:"members"`
	Failed  int       `json:"failed"`
}

// Reference is a complete inventory in one dimension within the visible scope.
// Its objects and findings are never added to the evaluated report.
type Reference struct {
	ID           string         `json:"id"`
	First        time.Time      `json:"first_observed_at"`
	Last         time.Time      `json:"last_observed_at"`
	Members      int            `json:"members"`
	Unit         string         `json:"unit"`
	Observations int            `json:"observations"`
	Objects      int            `json:"objects"`
	Checks       []CheckSummary `json:"checks,omitempty"`
}

// CheckSummary counts rule matches, not affected users or distinct incidents.
type CheckSummary struct {
	Rule         string      `json:"rule"`
	Title        string      `json:"title"`
	Severity     string      `json:"severity"`
	Confirmation string      `json:"confirmation"`
	Count        int         `json:"count"`
	Gaps         []string    `json:"gaps,omitempty"`
	NextAction   *NextAction `json:"next_action,omitempty"`
}
