package governance

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gatework/netops/v2/evidence"
)

// ErrInvalid reports an invalid window or policy.
var ErrInvalid = errors.New("governance: invalid")

// Class is the change class.
type Class string

// Change classes.
const (
	ClassStandard  Class = "standard"  // pre-approved, low-risk, repeatable
	ClassNormal    Class = "normal"    // reviewed and approved
	ClassEmergency Class = "emergency" // urgent, justified, reviewed afterwards
)

// Valid reports whether c is a known class.
func (c Class) Valid() bool { return c == ClassStandard || c == ClassNormal || c == ClassEmergency }

// Window is a recurring maintenance window, such as "Sat,Sun 01:00-05:00"
// in a time zone. A window whose end is before its start spans midnight
// and belongs to the day it starts.
type Window struct {
	days       []time.Weekday // empty means every day
	start, end int            // minutes after midnight
	loc        *time.Location
	text       string
}

func weekday(name string) (time.Weekday, bool) {
	for day := time.Sunday; day <= time.Saturday; day++ {
		full := day.String()
		if strings.EqualFold(name, full) || strings.EqualFold(name, full[:3]) {
			return day, true
		}
	}
	return 0, false
}

// ParseWindow parses "[Day,Day ]HH:MM-HH:MM" in loc (nil means UTC).
func ParseWindow(text string, loc *time.Location) (Window, error) {
	if loc == nil {
		loc = time.UTC
	}
	w := Window{loc: loc, text: strings.TrimSpace(text)}
	spec := w.text
	if days, rest, ok := strings.Cut(spec, " "); ok {
		for d := range strings.SplitSeq(days, ",") {
			wd, known := weekday(strings.TrimSpace(d))
			if !known {
				return Window{}, fmt.Errorf("%w: window day %q", ErrInvalid, d)
			}
			w.days = append(w.days, wd)
		}
		spec = strings.TrimSpace(rest)
	}
	from, to, ok := strings.Cut(spec, "-")
	if !ok {
		return Window{}, fmt.Errorf("%w: window %q is not HH:MM-HH:MM", ErrInvalid, text)
	}
	var err error
	if w.start, err = clock(from); err != nil {
		return Window{}, err
	}
	if w.end, err = clock(to); err != nil {
		return Window{}, err
	}
	if w.start == w.end {
		return Window{}, fmt.Errorf("%w: empty window %q", ErrInvalid, text)
	}
	return w, nil
}

func clock(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%w: time %q", ErrInvalid, s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

// Contains reports whether t falls inside the window.
func (w Window) Contains(t time.Time) bool {
	if w.loc == nil {
		return false
	}
	local := t.In(w.loc)
	m := local.Hour()*60 + local.Minute()
	day := local.Weekday()
	if w.start < w.end {
		return m >= w.start && m < w.end && w.onDay(day)
	}
	switch {
	case m >= w.start:
		return w.onDay(day)
	case m < w.end:
		return w.onDay((day + 6) % 7) // the window started yesterday
	}
	return false
}

// String returns the window as parsed, with its zone.
func (w Window) String() string {
	if w.loc == nil {
		return ""
	}
	return w.text + " " + w.loc.String()
}

func (w Window) onDay(d time.Weekday) bool { return len(w.days) == 0 || slices.Contains(w.days, d) }

// Freeze is a period during which normal changes are forbidden.
type Freeze struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Reason string    `json:"reason,omitempty"`
}

// Approval is one approver's consent to an exact plan digest.
// A nonempty Ticket restricts consent to that request ticket.
type Approval struct {
	Plan   evidence.Digest `json:"plan"`
	By     string          `json:"by"`
	At     time.Time       `json:"at"`
	Ticket string          `json:"ticket,omitempty"`
}

// Policy is the change policy.
type Policy struct {
	// Windows allow normal changes; none means any time.
	Windows []Window
	Freezes []Freeze
	// RequireTicket refuses normal and emergency changes without a ticket.
	RequireTicket bool
	// Approvals is the number of distinct approvers required per class.
	Approvals map[Class]int
	// ApprovalTTL expires approvals; zero means they never expire.
	ApprovalTTL time.Duration
	// MaxDevices caps the devices a single change may touch per class;
	// zero means no cap.
	MaxDevices map[Class]int
}

// Validate checks all classes, including keys a misspelled policy would
// otherwise silently treat as an unrestricted class.
func (p Policy) Validate() error {
	for _, limits := range []map[Class]int{p.Approvals, p.MaxDevices} {
		for class, n := range limits {
			if !class.Valid() || n < 0 {
				return fmt.Errorf("%w: class or limit", ErrInvalid)
			}
		}
	}
	if p.ApprovalTTL < 0 {
		return fmt.Errorf("%w: approval TTL", ErrInvalid)
	}
	for _, w := range p.Windows {
		if w.loc == nil {
			return fmt.Errorf("%w: empty window", ErrInvalid)
		}
	}
	for _, f := range p.Freezes {
		if f.From.IsZero() || !f.To.After(f.From) {
			return fmt.Errorf("%w: invalid freeze", ErrInvalid)
		}
	}
	return nil
}

// Request describes the change asking to execute.
type Request struct {
	Plan          evidence.Digest
	Class         Class
	Ticket        string
	Author        string
	Devices       int
	Approvals     []Approval
	Justification string // required for emergency bypasses
	Now           time.Time
}

// Reason is a stable refusal or bypass code.
type Reason string

// Reasons.
const (
	ReasonInvalidTime          Reason = "invalid_time"
	ReasonInvalidCount         Reason = "invalid_device_count"
	ReasonApprovalPredatesPlan Reason = "approval_predates_plan"
	ReasonTicketMismatch       Reason = "ticket_mismatch"
	ReasonInvalidAuthor        Reason = "invalid_author"
	ReasonInvalidApprover      Reason = "invalid_approver"
	ReasonDuplicateApproval    Reason = "duplicate_approval"
	ReasonApprovalFuture       Reason = "approval_in_future"
	ReasonInvalidPolicy        Reason = "invalid_policy"
	ReasonInvalidClass         Reason = "invalid_class"
	ReasonOutsideWindow        Reason = "outside_window"
	ReasonFrozen               Reason = "change_freeze"
	ReasonNoTicket             Reason = "no_ticket"
	ReasonApprovals            Reason = "insufficient_approvals"
	ReasonSelfApproval         Reason = "self_approval"
	ReasonApprovalExpired      Reason = "approval_expired"
	ReasonApprovalMismatch     Reason = "approval_for_other_plan"
	ReasonTooManyDevices       Reason = "too_many_devices"
	ReasonNoJustification      Reason = "no_justification"
	ReasonWindowBypassed       Reason = "window_bypassed"
	ReasonFreezeBypassed       Reason = "freeze_bypassed"
)

// Decision is the outcome of Gate.
type Decision struct {
	Allowed  bool     `json:"allowed"`
	Refusals []Reason `json:"refusals,omitempty"`
	Bypassed []Reason `json:"bypassed,omitempty"`
	// Approvers are the distinct, valid approvers counted.
	Approvers []string `json:"approvers,omitempty"`
}

// Gate decides whether r may execute under p.
func Gate(p Policy, r Request) Decision {
	var d Decision
	refuse := func(reason Reason) {
		if !slices.Contains(d.Refusals, reason) {
			d.Refusals = append(d.Refusals, reason)
		}
	}
	if !r.Class.Valid() {
		refuse(ReasonInvalidClass)
		return d
	}
	if p.Validate() != nil {
		refuse(ReasonInvalidPolicy)
	}
	if r.Now.IsZero() && (len(p.Windows) > 0 || len(p.Freezes) > 0 || len(r.Approvals) > 0) {
		refuse(ReasonInvalidTime)
	}
	if r.Devices < 0 || r.Devices == 0 && p.MaxDevices[r.Class] > 0 {
		refuse(ReasonInvalidCount)
	}
	if (p.Approvals[r.Class] > 0 || len(r.Approvals) > 0) && (r.Author == "" || strings.TrimSpace(r.Author) != r.Author) {
		refuse(ReasonInvalidAuthor)
	}
	emergency := r.Class == ClassEmergency
	if emergency && strings.TrimSpace(r.Justification) == "" {
		refuse(ReasonNoJustification)
	}
	if !inWindow(p.Windows, r.Now) && r.Class != ClassStandard {
		if emergency {
			d.Bypassed = append(d.Bypassed, ReasonWindowBypassed)
		} else {
			refuse(ReasonOutsideWindow)
		}
	}
	if frozen(p.Freezes, r.Now) {
		if emergency {
			d.Bypassed = append(d.Bypassed, ReasonFreezeBypassed)
		} else {
			refuse(ReasonFrozen)
		}
	}
	if p.RequireTicket && r.Class != ClassStandard && strings.TrimSpace(r.Ticket) == "" {
		refuse(ReasonNoTicket)
	}
	if limit := p.MaxDevices[r.Class]; limit > 0 && r.Devices > limit {
		refuse(ReasonTooManyDevices)
	}
	d.Approvers = approvers(p, r, refuse)
	if len(d.Approvers) < p.Approvals[r.Class] {
		refuse(ReasonApprovals)
	}
	d.Allowed = len(d.Refusals) == 0
	return d
}

func approvers(p Policy, r Request, refuse func(Reason)) []string {
	var out []string
	seen := make(map[string]bool, len(r.Approvals))
	for _, a := range r.Approvals {
		switch {
		case !a.Plan.Valid() || a.Plan != r.Plan:
			refuse(ReasonApprovalMismatch)
		case strings.TrimSpace(a.By) == "" || strings.TrimSpace(a.By) != a.By:
			refuse(ReasonInvalidApprover)
		case a.Ticket != "" && a.Ticket != r.Ticket:
			refuse(ReasonTicketMismatch)
		case a.By == r.Author:
			refuse(ReasonSelfApproval)
		case a.At.After(r.Now):
			refuse(ReasonApprovalFuture)
		case a.At.IsZero() || p.ApprovalTTL > 0 && r.Now.Sub(a.At) > p.ApprovalTTL:
			refuse(ReasonApprovalExpired)
		case seen[a.By]:
			refuse(ReasonDuplicateApproval)
		default:
			seen[a.By] = true
			out = append(out, a.By)
		}
	}
	slices.Sort(out)
	return out
}

func inWindow(windows []Window, t time.Time) bool {
	return len(windows) == 0 || slices.ContainsFunc(windows, func(w Window) bool { return w.Contains(t) })
}

func frozen(freezes []Freeze, t time.Time) bool {
	return slices.ContainsFunc(freezes, func(f Freeze) bool { return !t.Before(f.From) && t.Before(f.To) })
}
