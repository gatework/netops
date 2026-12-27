package environment

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/gatework/netops/v2/cache"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store/disk"
)

// CaptureSpool holds a live collector's bounded groups until the final receipts
// are available. A zero value is ready to use by the collector's serial consumer.
type CaptureSpool struct{ base, dir string }

// NewCaptureSpool stages raw captures under a private per-module temporary
// directory. Empty base preserves the standalone SDK's system temp default.
func NewCaptureSpool(base string) CaptureSpool { return CaptureSpool{base: base} }

// Put records one device's raw group, including partial responses.
func (s *CaptureSpool) Put(ctx context.Context, c capture.Capture) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if c.Empty() {
		return nil
	}
	if !c.Host.IsValid() {
		return errors.New("environment: capture has no host")
	}
	if s.dir == "" {
		if s.base != "" {
			if err := disk.PrepareDir(s.base); err != nil {
				return fmt.Errorf("environment: create staging directory: %w", err)
			}
		}
		s.dir, err = os.MkdirTemp(s.base, "gatework-capture-*")
		if err != nil {
			return fmt.Errorf("environment: stage capture: %w", err)
		}
	}
	f, err := os.OpenFile(s.path(c.Host, c.DeviceKey), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("environment: create staged capture: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := gob.NewEncoder(f).Encode(c); err != nil {
		return fmt.Errorf("environment: encode capture: %w", err)
	}
	return nil
}

// Get returns the group for this host. An unstarted device has no outputs.
func (s *CaptureSpool) Get(ctx context.Context, host netip.Addr) (c capture.Capture, err error) {
	return s.get(ctx, host, "")
}

// Close discards all temporary groups, including an interrupted collection.
func (s *CaptureSpool) Close() error {
	if s.dir == "" {
		return nil
	}
	return errors.Join(os.RemoveAll(s.dir))
}

// Members yields one attested capture at a time using final collection receipts.
func (s *CaptureSpool) Members(ctx context.Context, rs []cache.Receipt, project func(*Member)) iter.Seq2[Member, error] {
	return func(yield func(Member, error) bool) {
		for _, r := range rs {
			raw, err := s.get(ctx, r.Device.Mgmt, r.DeviceKey())
			if err != nil {
				yield(Member{}, err)
				return
			}
			member, err := AttestedMember(r, raw)
			if err == nil && project != nil {
				project(&member)
			}
			if !yield(member, err) || err != nil {
				return
			}
		}
	}
}

func (s *CaptureSpool) path(host netip.Addr, key string) string {
	return filepath.Join(s.dir, string(evidence.DigestString(host.String()+"\x00"+key)))
}

func (s *CaptureSpool) get(ctx context.Context, host netip.Addr, key string) (c capture.Capture, err error) {
	if err = ctx.Err(); err != nil {
		return c, err
	}
	if s.dir == "" {
		return c, nil
	}
	f, err := os.Open(s.path(host, key))
	if errors.Is(err, fs.ErrNotExist) && key != "" {
		return s.get(ctx, host, "")
	}
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("environment: open staged capture: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := gob.NewDecoder(f).Decode(&c); err != nil {
		return c, fmt.Errorf("environment: decode staged capture: %w", err)
	}
	if c.Host != host || key != "" && c.DeviceKey != key {
		return c, errors.New("environment: staged host mismatch")
	}
	return c, nil
}
