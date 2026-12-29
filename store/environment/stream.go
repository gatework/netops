package environment

import (
	"context"
	"errors"
	"iter"
	"path/filepath"
	"slices"
)

// SaveStream drains the producer before taking SQLite's writer lock. Private
// staging bounds live raw captures to one member. A producer's Index callback
// should retain only its prepared index, never the input capture. The final
// transaction verifies every command and atomically publishes all members.
func (s *DB) SaveStream(ctx context.Context, c Collection, members iter.Seq2[Member, error]) (err error) {
	if !c.validStream() || members == nil {
		return errors.New("environment: invalid collection")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	spool := NewCaptureSpool(filepath.Dir(s.path))
	defer func() { err = errors.Join(err, spool.Close()) }()
	type staged struct {
		member Member
		count  int
	}
	var prepared []staged
	for m, err := range members {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		count := len(m.Capture.Outputs)
		if err := stageMember(ctx, &spool, &m); err != nil {
			return err
		}
		prepared = append(prepared, staged{m, count})
	}
	return s.savePrepared(ctx, c, func(yield func(Member, error) bool) {
		for i, item := range prepared {
			prepared[i] = staged{}
			m := item.member
			if err := ctx.Err(); err != nil {
				yield(Member{}, err)
				return
			}
			if item.count > 0 {
				group, err := spool.get(ctx, m.Device.Mgmt, m.Receipt.DeviceKey())
				if err != nil {
					yield(Member{}, err)
					return
				}
				if len(group.Outputs) != item.count {
					yield(Member{}, integrityError("staged_capture_missing"))
					return
				}
				m.Capture.Outputs = group.Outputs
			}
			if !yield(m, nil) {
				return
			}
		}
	})
}

func stageMember(ctx context.Context, spool *CaptureSpool, m *Member) error {
	// The producer may reuse storage once yield returns.
	m.sample = prepareConfig(ctx, *m)
	m.Device = m.Device.Clone()
	m.Receipt = m.Receipt.Clone()
	m.Locations = slices.Clone(m.Locations)
	m.Findings = slices.Clone(m.Findings)
	m.Projection = slices.Clone(m.Projection)
	if m.Capture.Empty() {
		return nil
	}
	group := m.Capture
	// Use a normalized lookup identity without rewriting the caller's
	// original capture metadata. saveMember checks that identity on commit.
	group.Host, group.DeviceKey = m.Device.Mgmt, m.Receipt.DeviceKey()
	if err := spool.Put(ctx, group); err != nil {
		return err
	}
	m.Capture.Outputs = nil
	return nil
}
