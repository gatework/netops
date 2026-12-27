package report

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/gatework/netops/v2/assess"
)

// KV is one summary line.
type KV struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Table is a header and rows; short rows are padded with empty cells.
type Table struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

// Add appends a row.
func (t *Table) Add(cells ...string) { t.Rows = append(t.Rows, slices.Clone(cells)) }

// Section is one part of a document.
type Section struct {
	Title    string           `json:"title"`
	Text     []string         `json:"text,omitempty"`
	Table    *Table           `json:"table,omitempty"`
	Findings []assess.Finding `json:"findings,omitempty"`
}

// Document is a report.
type Document struct {
	Title     string    `json:"title"`
	Generated time.Time `json:"generated"`
	Summary   []KV      `json:"summary,omitempty"`
	Sections  []Section `json:"sections"`
}

// Findings renders findings as a table: severity, rule, subject, detail
// (the title when there is no detail), in the given order.
func Findings(fs []assess.Finding) *Table {
	t := &Table{Columns: []string{"severity", "rule", "subject", "detail"}}
	for _, f := range fs {
		detail := f.Detail
		if detail == "" {
			detail = f.Title
		}
		t.Add(f.Severity.String(), string(f.Rule), f.Subject.String(), detail)
	}
	return t
}

// MarshalJSON keeps an empty Sections list as [] for stable schemas.
func (d Document) MarshalJSON() ([]byte, error) {
	type plain Document
	if d.Sections == nil {
		d.Sections = []Section{}
	}
	return json.Marshal(plain(d))
}
