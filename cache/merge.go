package cache

// MergeOutcome describes what happened to one attempted observation in the
// current snapshot. This is independent of publication to an immutable batch.
type MergeOutcome string

// Current-snapshot outcomes in attempted command order.
const (
	MergePersisted       MergeOutcome = "persisted"        // this observation became current
	MergeIdentical       MergeOutcome = "identical"        // already current
	MergeSuperseded      MergeOutcome = "superseded"       // another observation won
	MergeRetainedSuccess MergeOutcome = "retained_success" // a failure lost to a success
	MergeFailed          MergeOutcome = "failed"           // the merge could not be committed
)

// CommandMerge names the snapshot decision for one input command.
type CommandMerge struct {
	Command string       `json:"command"`
	Outcome MergeOutcome `json:"outcome"`
}

// MergeReport follows input order, including repeated commands.
type MergeReport []CommandMerge

// Stored reports whether every input observation is present in the snapshot.
func (r MergeReport) Stored() bool {
	for _, m := range r {
		if m.Outcome != MergePersisted && m.Outcome != MergeIdentical {
			return false
		}
	}
	return len(r) > 0
}
