package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/store"
	"github.com/gatework/netops/store/backup"
)

// ReadConfig reads one configuration body by the original device identity.
// The returned member carries the approved digest, observation time and time basis.
func (s *Set) ReadConfig(ctx context.Context, host netip.Addr) (string, Member, error) {
	m, err := s.readable(ctx, host, "configuration")
	if err != nil {
		return "", m, err
	}
	body, err := backup.ReadTarget(ctx, s.ConfigDir(), m.Device, m.Digest)
	if errors.Is(err, backup.ErrIntegrity) {
		return "", m, ErrCorrupt
	}
	return body, m, err
}

// ReadCommands reads the selected command bodies of one runtime member. A nil
// filter keeps every command. All command receipts are bound to the manifest
// even when the caller only needs one body.
func (s *Set) ReadCommands(ctx context.Context, host netip.Addr, keep func(string) bool) (capture.Capture, error) {
	m, err := s.readable(ctx, host, "runtime")
	if err != nil {
		return capture.Capture{}, err
	}
	return s.commands(ctx, m, keep, true)
}

// VerifyMember checks all expected bodies of one member without retaining a
// fleet of configurations or runtime outputs in memory.
func (s *Set) VerifyMember(ctx context.Context, host netip.Addr) error {
	if s.Manifest.Kind == "configuration" {
		_, _, err := s.ReadConfig(ctx, host)
		return err
	}
	m, err := s.readable(ctx, host, "runtime")
	if err != nil {
		return err
	}
	_, err = s.commands(ctx, m, nil, false)
	return err
}

func (s *Set) readable(ctx context.Context, host netip.Addr, kind string) (Member, error) {
	if err := ctx.Err(); err != nil {
		return Member{}, err
	}
	if s.Manifest.Kind != kind {
		return Member{}, fmt.Errorf("snapshot: expected %s set, got %s", kind, s.Manifest.Kind)
	}
	m, ok := s.byHost[host.Unmap()]
	if !ok || s.root == "" {
		return Member{}, fmt.Errorf("snapshot: %s: %w", host, fs.ErrNotExist)
	}
	m.Device = m.Device.Clone()
	if m.Status != "available" && !(kind == "runtime" && m.Status == "partial") {
		return m, fmt.Errorf("snapshot: %s has no recorded body (%s): %w", host, m.Status, fs.ErrNotExist)
	}
	if !m.Digest.Valid() {
		return m, ErrCorrupt
	}
	return m, nil
}

type commandReceipt struct {
	sidecarFields
	path string
}

// Each canonical filename contains its 1-based position. Use that order even
// for captures exceeding 99 commands, where lexical and recording order differ.
func commandReceipts(ctx context.Context, dir string) ([]commandReceipt, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("snapshot: read runtime member: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			if !entry.Type().IsRegular() {
				return nil, ErrCorrupt
			}
			names = append(names, entry.Name())
		}
	}
	rows := make([]commandReceipt, len(names))
	for _, name := range names {
		prefix, _, _ := strings.Cut(name, "-")
		index, err := strconv.Atoi(prefix)
		if err != nil || index < 1 || index > len(rows) || rows[index-1].path != "" {
			return nil, ErrCorrupt
		}
		path := filepath.Join(dir, name)
		f, err := readSidecar(ctx, path)
		if err != nil {
			return nil, err
		}
		if f.Schema != Schema || f.DeclaredBytes == nil || f.Bytes < 0 || f.DeclaredSuccess == nil ||
			!evidence.Digest(f.SHA256).Valid() || name != outputName(index, f.Command)+".json" {
			return nil, ErrCorrupt
		}
		rows[index-1] = commandReceipt{sidecarFields: f, path: path}
	}
	return rows, nil
}

func (s *Set) commands(ctx context.Context, m Member, keep func(string) bool, retain bool) (capture.Capture, error) {
	host := m.Device.Mgmt
	rows, err := commandReceipts(ctx, filepath.Join(s.RuntimeDir(), host.String()))
	if err != nil {
		return capture.Capture{}, err
	}
	c := capture.Capture{Host: host, Outputs: []capture.Output{}}
	key := store.DeviceKey(m.Device, m.Device.Labels["view"])
	for i, row := range rows {
		if row.DeviceKey != "" && row.DeviceKey != key || i > 0 && row.DeviceKey != c.DeviceKey {
			return capture.Capture{}, ErrCorrupt
		}
		c.DeviceKey = row.DeviceKey
		if p := cleanPrompt(row.PromptAfter); p != "" {
			c.Prompt = p
		}
	}
	h := captureHash(host, c.Prompt)
	for _, row := range rows {
		hashCommand(h, row.output(row.Bytes), evidence.Digest(row.SHA256))
	}
	if h.Sum() != m.Digest {
		return capture.Capture{}, ErrCorrupt
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return capture.Capture{}, err
		}
		if keep != nil && !keep(row.Command) {
			continue
		}
		o, _, err := readOutputBody(ctx, row.path, row.sidecarFields, false)
		if err != nil {
			return capture.Capture{}, err
		}
		if retain {
			c.Outputs = append(c.Outputs, o)
		}
	}
	return c, ctx.Err()
}
