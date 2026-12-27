package archive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
)

// Import records a verified configuration at its original observation time.
// Older observations and exact repeats leave the archive untouched. Distinct
// content at the same time is a conflict. A preview never creates a store.
func Import(ctx context.Context, root string, e config.Backup, preview bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if e.Device == "" || e.At.IsZero() || len(e.Text) == 0 || len(e.Text) > MaxConfig {
		return false, fmt.Errorf("archive: invalid configuration import")
	}
	e.Normalized = evidence.DigestString(e.Text)
	var a *Archive
	var err error
	if preview {
		a, err = OpenExisting(root)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
	} else {
		a, err = Open(root)
	}
	if err != nil {
		return false, err
	}
	if !preview {
		lock, err := a.st.Lock(ctx, "archive/"+e.Device, lockWait)
		if err != nil {
			return false, err
		}
		defer lock.Close()
		publication, err := a.st.LockShared(ctx, archiveLock, lockWait)
		if err != nil {
			return false, err
		}
		defer publication.Close()
	}
	idx, err := a.index(ctx, e.Device)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return false, err
	}
	if n := len(idx.Versions); n > 0 {
		if e.At.Before(idx.Checked) {
			return false, nil
		}
		if e.At.Equal(idx.Checked) {
			if idx.Versions[n-1].Digest != e.Normalized {
				return false, fmt.Errorf("archive: conflicting configuration at %s", e.At)
			}
			_, err := a.Get(ctx, idx.Versions[n-1])
			return false, err
		}
	}
	// An independent import is still available in its pinned set. It must
	// not displace a successfully matched physical observation.
	if idx.Proof != nil && idx.Proof.Identity == cache.IdentityMatched {
		return false, nil
	}
	if !preview {
		idx.Proof, idx.ProofName = nil, "" // An imported file cannot attest a live session.
		if _, err := a.putLocked(ctx, e, idx, e.Normalized); err != nil {
			return false, err
		}
	}
	return true, nil
}

// OpenExisting opens a configuration archive without creating any directories.
func OpenExisting(root string) (*Archive, error) {
	st, err := store.OpenExisting(root)
	if err != nil {
		return nil, err
	}
	return &Archive{st: st}, nil
}

// Head describes the latest committed version and when it was last observed.
type Head struct {
	Proof   *cache.CommandReceipt `json:"proof,omitempty"`
	Version config.Version        `json:"version"`
	Checked time.Time             `json:"checked"`
}

// Head reads version metadata and observation time from one committed index.
func (a *Archive) Head(ctx context.Context, key string) (Head, error) {
	head, _, err := a.Status(ctx, key)
	if err != nil {
		return Head{}, err
	}
	if head == nil {
		return Head{}, ErrNotFound
	}
	return *head, nil
}

// Status reads the last successful observation and latest refresh attempt from
// one committed index. A failed first attempt has no head. Imports have no
// refresh receipt of their own. An unknown key returns ErrNotFound.
func (a *Archive) Status(ctx context.Context, key string) (*Head, *cache.Status, error) {
	idx, err := a.index(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if len(idx.Versions) == 0 {
		return nil, idx.Attempt, nil
	}
	return &Head{Proof: idx.Proof, Version: idx.Versions[len(idx.Versions)-1], Checked: idx.Checked}, idx.Attempt, nil
}
