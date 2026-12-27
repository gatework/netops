package cache

import (
	"errors"
	"time"

	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
)

type physical struct {
	command string
	digest  evidence.Digest
	at      time.Time
	failure failure.Code
}

func (c CommandReceipt) physical() physical {
	return physical{c.Command, c.Digest, c.ObservedAt.UTC(), c.Failure}
}

// Alignment binds references to actual observations. Proofs follow capture order,
// with zero entries for unclaimed observations. Positions follows receipt
// dimensions and their commands, one-based, with zero for unavailable commands.
type Alignment struct {
	Proofs    []CommandReceipt
	Positions [][]int
}

// AlignCommands matches physical executions before reconciling their sources.
// Each dimension consumes repeated executions independently. Callers checking
// raw observations omit input sources. Replay supplies the verified sources.
func AlignCommands(r Receipt, observations []CommandReceipt) (Alignment, error) {
	index := make(map[physical][]int, len(observations))
	for i, o := range observations {
		key := o.physical()
		index[key] = append(index[key], i)
	}
	a := Alignment{Proofs: make([]CommandReceipt, len(observations)), Positions: make([][]int, len(r.Dimensions))}
	for i, d := range r.Dimensions {
		if err := a.alignDimension(i, d, index); err != nil {
			return Alignment{}, err
		}
	}
	if !alignedIdentity(r) {
		return Alignment{}, errors.New("cache: contradictory identity")
	}
	for i, o := range observations {
		p := a.Proofs[i]
		if p.Source != "" && (o.Source != "" || o.CollectionID != "" || o.Identity != "") && (o.CollectionID != p.CollectionID || o.Identity != p.Identity) {
			return Alignment{}, errors.New("cache: mismatched collection")
		}
		if o.Source != "" && o.Source != a.Proofs[i].Source {
			return Alignment{}, errors.New("cache: mismatched observation source")
		}
	}
	return a, nil
}

func alignedIdentity(r Receipt) bool {
	current := ObservationIdentity(r.Dimensions)
	if r.Identity == "" || r.Identity == current {
		return true
	}
	// Older receipts included the unavailable identity of every skipped
	// probe. Accept that conservative summary without upgrading it. Each
	// dimension and command has already passed its own proof checks.
	if r.Identity == IdentityUnavailable && current == IdentityMatched {
		for _, dim := range r.Dimensions {
			if dim.Status == evidence.StatusNotRequested && len(dim.Commands) == 0 && dim.Identity == IdentityUnavailable {
				return true
			}
		}
	}
	return false
}

func (d DimensionReceipt) checkSummary() error {
	summary := SummarizeCommands(d.Dimension, d.Commands)
	if d.Status.Usable() && (!summary.Status.Usable() || d.Status.Complete() && !summary.Status.Complete() ||
		d.Source != "" && d.Source != summary.Source || !d.ObservedAt.IsZero() && !d.ObservedAt.Equal(summary.ObservedAt)) ||
		d.Identity != "" && d.Identity != summary.Identity {
		return errors.New("cache: contradictory dimension receipt")
	}
	return nil
}

func (c CommandReceipt) checkProof(complete bool) error {
	if !c.Source.Available() || c.Command == "" || c.ObservedAt.IsZero() || !c.Digest.Valid() || complete && c.Failure != "" {
		return errors.New("cache: invalid command receipt")
	}
	if c.Identity != "" && !c.Identity.Valid() || c.Identity == IdentityMatched && c.CollectionID == "" {
		return errors.New("cache: invalid command identity")
	}
	return nil
}

func (a *Alignment) alignDimension(i int, d DimensionReceipt, index map[physical][]int) error {
	if err := d.checkSummary(); err != nil {
		return err
	}
	used := make(map[physical]int)
	last := make(map[string]int)
	a.Positions[i] = make([]int, len(d.Commands))
	for j, c := range d.Commands {
		if c.Source == SourceUnavailable && c.Digest == "" && c.ObservedAt.IsZero() && d.Status != evidence.StatusComplete {
			continue
		}
		if err := c.checkProof(d.Status.Complete()); err != nil {
			return err
		}
		key := c.physical()
		n := used[key]
		if n >= len(index[key]) {
			return errors.New("cache: missing command observation")
		}
		pos := index[key][n] + 1
		if pos <= last[c.Command] {
			return errors.New("cache: reordered command")
		}
		a.Positions[i][j] = pos
		last[c.Command] = pos
		used[key]++
		c.ObservedAt = key.at
		if prior := a.Proofs[pos-1]; prior.Source != "" && (prior.CollectionID != c.CollectionID || prior.Identity != c.Identity) {
			return errors.New("cache: conflicting command identities")
		}
		if p := a.Proofs[pos-1].Source; p != "" && p != c.Source {
			// Independent TTLs may disagree about the same historical bytes.
			if !(p == SourceReused && c.Source == SourceFallback || p == SourceFallback && c.Source == SourceReused) {
				return errors.New("cache: conflicting command sources")
			}
			c.Source = SourceFallback
		}
		a.Proofs[pos-1] = c
	}
	return nil
}
