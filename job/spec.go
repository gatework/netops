package job

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// ErrInvalid reports an invalid spec or job.
var ErrInvalid = errors.New("job: invalid")

// Spec is a schedule. The zero Spec never fires.
type Spec struct {
	text    string
	every   time.Duration
	aligned bool
	offset  time.Duration
	cron    cron.Schedule
	loc     *time.Location
}

// Every schedules a job at a fixed interval with the scheduler's one-second
// resolution. Callers can enforce the sampling minimum of their device.
func Every(interval time.Duration) (Spec, error) {
	if interval < time.Second {
		return Spec{}, fmt.Errorf("%w: interval must be at least 1s", ErrInvalid)
	}
	return Spec{text: "@every " + interval.String(), every: interval}, nil
}

// Aligned schedules absolute intervals from the UTC Unix epoch. Unlike
// Every, a restart preserves phase and a slow job skips elapsed slots.
func Aligned(interval, offset time.Duration) (Spec, error) {
	if interval < time.Second || interval%time.Second != 0 || offset < 0 || offset >= interval || offset%time.Second != 0 {
		return Spec{}, fmt.Errorf("%w: invalid aligned interval", ErrInvalid)
	}
	return Spec{text: fmt.Sprintf("@aligned %s +%s", interval, offset), every: interval, aligned: true, offset: offset}, nil
}

// ParseSpec parses expr in loc (nil means UTC).
func ParseSpec(expr string, loc *time.Location) (Spec, error) {
	if loc == nil {
		loc = time.UTC
	}
	expr = strings.TrimSpace(expr)
	s := Spec{text: expr, loc: loc}
	switch expr {
	case "@hourly":
		expr = "0 * * * *"
	case "@daily", "@midnight":
		expr = "0 0 * * *"
	case "@weekly":
		expr = "0 0 * * 0"
	case "@monthly":
		expr = "0 0 1 * *"
	}
	if rest, ok := strings.CutPrefix(expr, "@every "); ok {
		d, err := time.ParseDuration(strings.TrimSpace(rest))
		if err != nil || d < time.Minute {
			return Spec{}, fmt.Errorf("%w: @every needs a duration of at least 1m", ErrInvalid)
		}
		s.every = d
		return s, nil
	}
	if err := validateCron(expr); err != nil {
		return Spec{}, err
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	schedule, err := parser.Parse(expr)
	if err != nil {
		// Parser errors may contain user input.
		return Spec{}, fmt.Errorf("%w: cron field out of range (use 0 for Sunday)", ErrInvalid)
	}
	s.cron = schedule
	return s, nil
}

// Restrict the entry grammar before calling the library. In particular,
// never let a spec select a time zone or trigger a time zone file lookup.
var cronPart = regexp.MustCompile(`^(?:\*|[0-9]+(?:-[0-9]+)?)(?:/[0-9]+)?$`)

func validateCron(expr string) error {
	fields := strings.Fields(expr)
	widths := [...]int{60, 24, 31, 12, 7}
	if len(fields) != len(widths) {
		return fmt.Errorf("%w: expected five numeric cron fields", ErrInvalid)
	}
	for i, field := range fields {
		for part := range strings.SplitSeq(field, ",") {
			if !cronPart.MatchString(part) {
				return fmt.Errorf("%w: invalid cron field %d", ErrInvalid, i+1)
			}
			if _, step, ok := strings.Cut(part, "/"); ok {
				n, err := strconv.Atoi(step)
				if err != nil || n < 1 || n > widths[i] {
					return fmt.Errorf("%w: invalid step in field %d", ErrInvalid, i+1)
				}
			}
		}
	}
	return nil
}

// String returns the expression as given.
func (s Spec) String() string { return s.text }

// Next returns the first firing strictly after t, or the zero time when
// the spec never fires within five years.
func (s Spec) Next(after time.Time) time.Time {
	switch {
	case s.aligned:
		seconds := int64(s.every / time.Second)
		phase := (after.Unix()%seconds - int64(s.offset/time.Second)) % seconds
		if phase < 0 {
			phase += seconds
		}
		return time.Unix(after.Unix()+seconds-phase, 0).UTC()
	case s.every > 0:
		return after.Add(s.every).Truncate(time.Second)
	case s.cron == nil:
		return time.Time{}
	}
	return s.cron.Next(after.In(s.loc))
}
