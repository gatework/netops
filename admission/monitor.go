package admission

import (
	"time"

	"github.com/gatework/netops/v2/batch"
)

func (j *job) DeviceTimeout() time.Duration { return j.timeout }

func (j *job) Plan(n int) { j.update(func(s *Snapshot) { s.Planned += n }) }
func (j *job) Start()     { j.update(func(s *Snapshot) { s.Started++ }) }
func (j *job) Finish(state batch.State) {
	j.update(func(s *Snapshot) {
		s.Completed++
		switch state {
		case batch.StateSucceeded:
			// Completed already includes all outcomes.
		case batch.StateFailed:
			s.Failed++
		case batch.StateSkipped:
			s.Skipped++
		}
	})
}
func (j *job) Persist() func() {
	j.update(func(s *Snapshot) { s.Persisting++ })
	return func() { j.update(func(s *Snapshot) { s.Persisting-- }) }
}
