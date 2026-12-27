package snapshot

import (
	"context"
	"slices"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
)

// MergeReport returns the merged snapshot and the disposition of each input
// command in the same generation. A failed commit attests no new observations.
func (s *Store) MergeReport(ctx context.Context, fresh capture.Capture) (capture.Capture, cache.MergeReport, error) {
	report := newReport(fresh)
	merged, _, err := s.merge(ctx, fresh, false, report)
	if err != nil {
		return capture.Capture{}, failed(report), err
	}
	return merged, report, nil
}

// MergeReport reports the decisions for the selected device's snapshot.
func (f *Fleet) MergeReport(ctx context.Context, fresh capture.Capture) (capture.Capture, cache.MergeReport, error) {
	st, err := f.deviceStore(fresh.Host, true)
	if err != nil {
		return capture.Capture{}, failed(newReport(fresh)), err
	}
	return st.MergeReport(ctx, fresh)
}

// MergeCommandsReport reports a selective update in the selected device store.
func (f *Fleet) MergeCommandsReport(ctx context.Context, fresh capture.Capture) (cache.MergeReport, error) {
	if err := ctx.Err(); err != nil {
		return failed(newReport(fresh)), err
	}
	st, err := f.deviceStore(fresh.Host, true)
	if err != nil {
		return failed(newReport(fresh)), err
	}
	return st.MergeCommandsReport(ctx, fresh)
}

func newReport(c capture.Capture) cache.MergeReport {
	report := make(cache.MergeReport, len(c.Outputs))
	for i, o := range c.Outputs {
		report[i] = cache.CommandMerge{Command: o.Command, Outcome: cache.MergePersisted}
	}
	return report
}

func failed(r cache.MergeReport) cache.MergeReport {
	for i := range r {
		r[i].Outcome = cache.MergeFailed
	}
	return r
}

func sameOutput(a, b capture.Output) bool {
	if !a.SameObservation(b) || a.Duration != b.Duration || a.Prompt != b.Prompt {
		return false
	}
	if a.RecordedPrompts == nil || b.RecordedPrompts == nil {
		return a.RecordedPrompts == b.RecordedPrompts
	}
	return *a.RecordedPrompts == *b.RecordedPrompts
}

// classify observes the actual winners instead of repeating the merge policy.
// A changed device starts its own history and retains every fresh output.
func classify(report cache.MergeReport, old, fresh, merged capture.Capture) {
	if old.DeviceKey != fresh.DeviceKey {
		return
	}
	winners := make(map[string]capture.Output, len(merged.Outputs))
	for _, o := range merged.Outputs {
		winners[o.Command] = o
	}
	previous := make(map[string]capture.Output, len(old.Outputs))
	for _, o := range old.Outputs {
		previous[o.Command] = o
	}
	// Equal repeated inputs collapse to one winning physical observation.
	for i, o := range slices.Backward(fresh.Outputs) {
		winner, ok := winners[o.Command]
		switch {
		case !ok:
			report[i].Outcome = cache.MergeSuperseded
		case !o.OK() && winner.OK():
			report[i].Outcome = cache.MergeRetainedSuccess
		case !o.SameObservation(winner):
			report[i].Outcome = cache.MergeSuperseded
		default:
			if o.SameObservation(previous[o.Command]) {
				report[i].Outcome = cache.MergeIdentical
			}
			delete(winners, o.Command)
		}
	}
}
