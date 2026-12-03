package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gatework/netops/store/disk"

	"github.com/gatework/netops/cache"
	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/device"
	"github.com/gatework/netops/evidence"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/store"
)

// Schema is the sidecar schema written by this package.
const Schema = 1

// MaxOutput bounds one stored output.
const MaxOutput = 64 << 20

const (
	maxSidecar = 1 << 20
	statusDir  = ".status"
	lockWait   = 10 * time.Second
	staleAge   = 10 * time.Minute
)

// ErrCorrupt reports a sidecar or output that fails verification.
var ErrCorrupt = errors.New("snapshot: corrupt capture")

// Sidecar describes one stored output. Field names follow the
// net-connector batch layout.
type Sidecar struct {
	DeviceKey    string    `json:"device_key,omitempty"`
	Schema       int       `json:"schema,omitempty"`
	Command      string    `json:"command"`
	Success      bool      `json:"success"`
	DurationMS   int64     `json:"duration_ms"`
	Bytes        int       `json:"bytes"`
	SHA256       string    `json:"sha256"`
	PromptBefore string    `json:"prompt_before,omitempty"`
	PromptAfter  string    `json:"prompt_after,omitempty"`
	RecordedAt   time.Time `json:"recorded_at"`
	Error        string    `json:"error,omitempty"`
}

// Store is a snapshot root. It is safe for concurrent use.
type Store struct {
	root *store.Store
}

// Open opens or creates a private snapshot root.
func Open(root string) (*Store, error) {
	st, err := store.Open(root)
	if err != nil {
		return nil, err
	}
	return &Store{root: st}, nil
}

// OpenExisting validates a private snapshot root without creating it.
func OpenExisting(root string) (*Store, error) {
	st, err := store.OpenExisting(root)
	if err != nil {
		return nil, err
	}
	return &Store{root: st}, nil
}

// OpenDevice opens the runtime cache for one inventory device in an environment.
func OpenDevice(environmentCache string, d device.Device) (*Store, error) {
	root, err := deviceRoot(environmentCache, d)
	if err != nil {
		return nil, err
	}
	return Open(root)
}

func deviceRoot(environmentCache string, d device.Device) (string, error) {
	d = d.Normalize()
	if err := d.Validate(); err != nil {
		return "", err
	}
	if environmentCache == "" || d.Platform == "" {
		return "", errors.New("snapshot: environment cache and platform required")
	}
	return filepath.Join(environmentCache, "runtime", store.DeviceKey(d, d.Labels["view"])), nil
}

// Root returns the absolute root directory.
func (s *Store) Root() string { return s.root.Root() }

// Hosts returns the stored device addresses in address order.
func (s *Store) Hosts() ([]netip.Addr, error) { return hosts(s.root.Root(), true) }

// List returns the device directories under root in address order. It
// only reads, so root need not be a private store (a corpus, an export).
func List(root string) ([]string, error) {
	hs, err := hosts(root, false)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(hs))
	for i, h := range hs {
		out[i] = filepath.Join(root, h.String())
	}
	return out, nil
}

// ReadAll reads an exported snapshot without creating a cache or lock files.
func ReadAll(ctx context.Context, root string) ([]capture.Capture, error) {
	return ReadSelected(ctx, root, nil)
}

// ReadSelected reads only the selected hosts from a fixed export; nil includes every host.
func ReadSelected(ctx context.Context, root string, keep func(netip.Addr) bool) ([]capture.Capture, error) {
	hs, err := hosts(root, false)
	if err != nil {
		return nil, err
	}
	captures := make([]capture.Capture, 0)
	for _, h := range hs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if keep != nil && !keep(h) {
			continue
		}
		c, err := ReadDir(ctx, filepath.Join(root, h.String()))
		if err != nil {
			return nil, err
		}
		captures = append(captures, c)
	}
	return captures, nil
}

func hosts(root string, includeBackup bool) ([]netip.Addr, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	var out []netip.Addr
	for _, e := range entries {
		name := e.Name()
		if includeBackup {
			name = strings.TrimSuffix(name, ".old")
		}
		if a, err := netip.ParseAddr(name); err == nil && e.IsDir() && a.String() == name {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return slices.Compact(out), nil
}

// Load returns the capture of host; ok is false when none is stored.
func (s *Store) Load(ctx context.Context, host netip.Addr) (capture.Capture, bool, error) {
	return s.LoadCommands(ctx, host, nil)
}

// LoadCommands verifies only the requested command bodies. A nil list loads all commands.
func (s *Store) LoadCommands(ctx context.Context, host netip.Addr, commands []string) (capture.Capture, bool, error) {
	dir := s.dir(host)
	lock, err := s.lockCapture(ctx, host)
	if err != nil {
		return capture.Capture{}, false, err
	}
	defer lock.Close()
	var keep func(string) bool
	if commands != nil {
		keep = func(cmd string) bool { return slices.Contains(commands, cmd) }
	}
	return loadStored(ctx, dir, host, keep)
}

func loadStored(ctx context.Context, dir string, host netip.Addr, keep func(string) bool) (capture.Capture, bool, error) {
	c, err := readCapture(ctx, dir, host.Unmap(), keep, false)
	if err != nil {
		var pathErr *fs.PathError
		if errors.Is(err, fs.ErrNotExist) && errors.As(err, &pathErr) && pathErr.Path == dir {
			backup := dir + ".old"
			c, err = readCapture(ctx, backup, host.Unmap(), keep, false)
			if errors.Is(err, fs.ErrNotExist) && errors.As(err, &pathErr) && pathErr.Path == backup {
				return capture.Capture{}, false, nil
			}
			return c, err == nil, err
		}
		return capture.Capture{}, false, err
	}
	return c, true, nil
}

// LoadAll returns every stored capture in address order.
func (s *Store) LoadAll(ctx context.Context) ([]capture.Capture, error) {
	hs, err := s.Hosts()
	if err != nil {
		return nil, err
	}
	out := make([]capture.Capture, 0, len(hs))
	for _, h := range hs {
		c, ok, err := s.Load(ctx, h)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// Save atomically replaces the stored capture of c.Host. Callers that merge
// should use Merge, which holds the device lock.
func (s *Store) Save(ctx context.Context, c capture.Capture) error {
	if !c.Host.IsValid() {
		return fmt.Errorf("snapshot: capture without host")
	}
	lock, err := s.lockCapture(ctx, c.Host)
	if err != nil {
		return err
	}
	defer lock.Close()
	return WriteDir(ctx, s.dir(c.Host), c)
}

// Merge combines fresh with the stored capture of the same device under the
// device lock and saves the result, which it returns.
func (s *Store) Merge(ctx context.Context, fresh capture.Capture) (capture.Capture, error) {
	merged, _, err := s.merge(ctx, fresh, false)
	return merged, err
}

// Lock acquires the writer lock of host.
func (s *Store) Lock(ctx context.Context, host netip.Addr) (io.Closer, error) {
	return s.root.Lock(ctx, "snapshot/"+host.Unmap().String(), lockWait)
}

// LockRefresh serializes online refreshes independently of short snapshot writes.
func (s *Store) LockRefresh(ctx context.Context, host netip.Addr) (io.Closer, error) {
	return s.root.Lock(ctx, "refresh/"+host.Unmap().String(), 10*time.Minute)
}

// Status returns the refresh status of host; ok is false when none is
// recorded or the record is unreadable (a damaged status only loses
// back-off, so it is not an error).
func (s *Store) Status(ctx context.Context, host netip.Addr) (st cache.Status, ok bool, err error) {
	return ReadStatus(ctx, s.root.Root(), host)
}

// ReadStatus reads the receipt in an existing snapshot directory without creating it.
// Missing or invalid metadata is treated as absent, as it is in Store.Status.
func ReadStatus(ctx context.Context, root string, host netip.Addr) (cache.Status, bool, error) {
	if !host.IsValid() || host.Zone() != "" {
		return cache.Status{}, false, nil
	}
	body, _, err := disk.ReadFile(ctx, filepath.Join(root, statusDir, host.Unmap().String()+".json"), maxSidecar)
	if ctx.Err() != nil {
		return cache.Status{}, false, ctx.Err()
	}
	var out cache.Status
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err != nil || decoder.Decode(&out) != nil {
		return cache.Status{}, false, nil //nolint:nilerr // invalid history is treated as absent
	}
	if out.Receipt != nil && out.Receipt.Device.Mgmt.Unmap() != host.Unmap() {
		return cache.Status{}, false, nil
	}
	return out, true, nil
}

// SetStatus records the refresh status of host.
func (s *Store) SetStatus(ctx context.Context, host netip.Addr, st cache.Status) error {
	lock, err := s.root.Lock(ctx, "status/"+host.String(), lockWait)
	if err != nil {
		return err
	}
	defer lock.Close()
	prev, ok, err := s.Status(ctx, host)
	if err != nil {
		return err
	}
	if ok {
		// A slower, older attempt cannot replace a newer failure or success.
		sameDevice := st.Receipt == nil || prev.Receipt == nil || st.Receipt.DeviceKey() == prev.Receipt.DeviceKey()
		latestSuccess := st.LastSuccess
		if prev.LastSuccess.After(latestSuccess) {
			latestSuccess = prev.LastSuccess
		}
		if prev.LastAttempt.After(st.LastAttempt) {
			st = prev
		}
		if sameDevice {
			st.LastSuccess = latestSuccess
		}
	}
	_, err = s.root.WriteJSON(ctx, statusDir+"/"+host.String()+".json", st)
	return err
}

// StatusHosts includes devices that failed before producing any command output.
func (s *Store) StatusHosts() ([]netip.Addr, error) {
	return statusHosts(s.Root(), true)
}

// ListStatusHosts enumerates capture and status-only hosts in an existing
// snapshot directory without opening or creating a private store.
func ListStatusHosts(root string) ([]netip.Addr, error) {
	return statusHosts(root, false)
}

func statusHosts(root string, includeBackup bool) ([]netip.Addr, error) {
	hosts, err := hosts(root, includeBackup)
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(filepath.Join(root, statusDir))
	if errors.Is(err, fs.ErrNotExist) {
		return hosts, nil
	}
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if f.Type().IsRegular() {
			name, ok := strings.CutSuffix(f.Name(), ".json")
			a, err := netip.ParseAddr(name)
			if ok && err == nil {
				hosts = append(hosts, a)
			}
		}
	}
	slices.SortFunc(hosts, netip.Addr.Compare)
	return slices.Compact(hosts), nil
}

// Prune removes staging and backup directories older than ten minutes,
// left behind by interrupted saves. It returns how many it removed.
func (s *Store) Prune(now time.Time) (int, error) {
	entries, err := os.ReadDir(s.root.Root())
	if err != nil {
		return 0, fmt.Errorf("snapshot: %w", err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() || !leftover(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < staleAge {
			continue
		}
		// An interrupted swap can leave the previous capture as the only copy.
		if host, ok := strings.CutSuffix(e.Name(), ".old"); ok {
			current, err := os.Lstat(filepath.Join(s.Root(), host))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return n, fmt.Errorf("snapshot: prune: %w", err)
			}
			if !current.IsDir() {
				continue
			}
		}
		if err := os.RemoveAll(filepath.Join(s.root.Root(), e.Name())); err != nil {
			return n, fmt.Errorf("snapshot: prune: %w", err)
		}
		n++
	}
	return n, nil
}

// ImportResult counts an import.
type ImportResult struct {
	Devices int          `json:"devices"`
	Updated int          `json:"updated"`
	Skipped []netip.Addr `json:"skipped,omitempty"`
}

func importCapture(ctx context.Context, dst string, fresh capture.Capture, preview bool) (bool, error) {
	if preview {
		old, found, err := loadStored(ctx, filepath.Join(dst, fresh.Host.String()), fresh.Host, nil)
		if err != nil {
			return false, err
		}
		if !found {
			return true, nil
		}
		return importUpdate(old, fresh)
	}
	st, err := Open(dst)
	if err != nil {
		return false, err
	}
	_, updated, err := st.merge(ctx, fresh, true)
	return updated, err
}

// importUpdate requires an unambiguous observation before changing the live cache.
func importUpdate(old, fresh capture.Capture) (bool, error) {
	changed := false
	for _, o := range fresh.Outputs {
		prev, ok := old.Output(o.Command)
		if ok && prev.OK() && o.OK() && o.RecordedAt.Equal(prev.RecordedAt) && o.Raw != prev.Raw {
			return false, fmt.Errorf("%w: conflicting observations of %q at %s", ErrCorrupt, o.Command, o.RecordedAt)
		}
		if !ok || o.OK() && !prev.OK() || o.OK() == prev.OK() && o.RecordedAt.After(prev.RecordedAt) {
			changed = true
		}
	}
	return changed, nil
}

// lockCapture protects a generation during reads and replacement. It is
// separate from Lock, which callers may hold across several store operations.
func (s *Store) lockCapture(ctx context.Context, host netip.Addr) (io.Closer, error) {
	return s.root.Lock(ctx, "capture/"+host.Unmap().String(), lockWait)
}

// merge reports whether it wrote a capture. Import checks freshness under
// the same lock as the write so concurrent imports count each update once.
func (s *Store) merge(ctx context.Context, fresh capture.Capture, onlyNewer bool) (capture.Capture, bool, error) {
	lock, err := s.Lock(ctx, fresh.Host)
	if err != nil {
		return capture.Capture{}, false, err
	}
	defer lock.Close()
	old, ok, err := s.Load(ctx, fresh.Host)
	if err != nil {
		return capture.Capture{}, false, err
	}
	if ok {
		if onlyNewer {
			changed, err := importUpdate(old, fresh)
			if err != nil || !changed {
				return old, false, err
			}
		}
		fresh = old.Merge(fresh)
	}
	if err := s.Save(ctx, fresh); err != nil {
		return capture.Capture{}, false, err
	}
	return fresh, true, nil
}

func (s *Store) dir(host netip.Addr) string {
	return filepath.Join(s.root.Root(), host.Unmap().String())
}

// ReadDir reads one device directory in any supported layout. The host is
// taken from the directory name.
func ReadDir(ctx context.Context, dir string) (capture.Capture, error) {
	return ReadDirSome(ctx, dir, nil)
}

// ReadDirSome is ReadDir limited to the commands keep accepts; nil keeps
// every command. Skipped outputs are neither read nor verified, so loading
// one dimension of a large fleet stays cheap.
func ReadDirSome(ctx context.Context, dir string, keep func(command string) bool) (capture.Capture, error) {
	host, err := netip.ParseAddr(filepath.Base(dir))
	if err != nil {
		return capture.Capture{}, fmt.Errorf("snapshot: %s is not a device directory", filepath.Base(dir))
	}
	return readCapture(ctx, dir, host, keep, false)
}

// ReadLegacyDir reads an exported device directory whose unversioned receipts
// may omit the byte count and success flag. Such a receipt needs a body file to
// supply an answer. Declared failures, lengths and digests remain authoritative.
// An export with an arbitrary directory name has an unspecified host.
func ReadLegacyDir(ctx context.Context, dir string, keep func(string) bool) (capture.Capture, error) {
	host, _ := netip.ParseAddr(filepath.Base(dir))
	return readCapture(ctx, dir, host, keep, true)
}

func readCapture(ctx context.Context, dir string, host netip.Addr, keep func(string) bool, legacy bool) (capture.Capture, error) {
	if err := ctx.Err(); err != nil {
		return capture.Capture{}, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return capture.Capture{}, fmt.Errorf("snapshot: %w", err)
	}
	c := capture.Capture{Host: host, Outputs: []capture.Output{}}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if err := ctx.Err(); err != nil {
			return capture.Capture{}, err
		}
		o, meta, err := readOutput(ctx, path, keep, legacy)
		if errors.Is(err, errSkipped) {
			continue
		}
		if err != nil {
			return capture.Capture{}, err
		}
		if len(c.Outputs) != 0 && c.DeviceKey != meta.DeviceKey {
			return capture.Capture{}, fmt.Errorf("%w: conflicting device identity", ErrCorrupt)
		}
		c.DeviceKey = meta.DeviceKey
		if p := cleanPrompt(meta.PromptAfter); p != "" {
			c.Prompt = p
		}
		c.Outputs = append(c.Outputs, o)
	}
	return c, nil
}

var errSkipped = errors.New("snapshot: skipped")

// ReadSidecar reads metadata from a command's JSON sidecar, up to 1 MiB.
// Schema zero denotes the legacy layout. Success is false when omitted.
// Size and digest describe the companion output; ReadDir verifies its bytes.
func ReadSidecar(ctx context.Context, path string) (Sidecar, error) {
	fields, err := readSidecar(ctx, path)
	return fields.Sidecar, err
}

// Preserve the distinction between an omitted field and a declared zero.
type sidecarFields struct {
	Sidecar
	DeclaredBytes   *int  `json:"bytes"`
	DeclaredSuccess *bool `json:"success"`
}

func readSidecar(ctx context.Context, path string) (sidecarFields, error) {
	raw, _, err := disk.ReadFile(ctx, path, maxSidecar)
	if err != nil {
		return sidecarFields{}, fmt.Errorf("snapshot: %s: %w", filepath.Base(path), err)
	}
	var fields sidecarFields
	if err := json.Unmarshal(raw, &fields); err != nil || fields.Command == "" || fields.Schema < 0 || fields.Schema > Schema {
		return sidecarFields{}, fmt.Errorf("%w: %s", ErrCorrupt, filepath.Base(path))
	}
	if fields.DeclaredBytes != nil {
		fields.Bytes = *fields.DeclaredBytes
	}
	if fields.DeclaredSuccess != nil {
		fields.Success = *fields.DeclaredSuccess
	}
	if fields.Schema == 0 && fields.Error != "" {
		fields.Success = false
	}
	return fields, nil
}

func readOutput(ctx context.Context, path string, keep func(string) bool, legacy bool) (capture.Output, Sidecar, error) {
	fields, err := readSidecar(ctx, path)
	if err != nil {
		return capture.Output{}, Sidecar{}, err
	}
	meta := fields.Sidecar
	if keep != nil && !keep(meta.Command) {
		return capture.Output{}, meta, errSkipped
	}
	return readOutputBody(ctx, path, fields, legacy)
}

// BodyPath returns the text body for a command sidecar, including older exports.
func BodyPath(sidecar string) string {
	base := strings.TrimSuffix(sidecar, ".json")
	if _, err := os.Lstat(base + ".txt"); errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(base + ".output"); err == nil {
			return base + ".output"
		}
	}
	return base + ".txt"
}

func readOutputBody(ctx context.Context, path string, fields sidecarFields, legacy bool) (capture.Output, Sidecar, error) {
	meta := fields.Sidecar
	optional := legacy && meta.Schema == 0
	outPath := BodyPath(path)
	body, sha, err := disk.ReadFile(ctx, outPath, MaxOutput)
	if err == nil && strings.HasSuffix(outPath, ".txt") {
		old := strings.TrimSuffix(path, ".json") + ".output"
		_, other, oldErr := disk.ReadFile(ctx, old, MaxOutput)
		if oldErr == nil && other != sha {
			return capture.Output{}, meta, fmt.Errorf("%w: conflicting .txt and .output", ErrCorrupt)
		}
		if oldErr != nil && !errors.Is(oldErr, fs.ErrNotExist) {
			return capture.Output{}, meta, oldErr
		}
	}
	declaredFailure := meta.Error != "" || fields.DeclaredSuccess != nil && !*fields.DeclaredSuccess
	switch {
	case errors.Is(err, fs.ErrNotExist) && meta.Schema == 0 && meta.Bytes == 0 && (!optional || fields.DeclaredBytes != nil || declaredFailure):
		body = nil
		sha = string(evidence.DigestString(""))
	case err != nil:
		return capture.Output{}, meta, fmt.Errorf("snapshot: %s: %w", filepath.Base(outPath), err)
	}
	if (!optional || fields.DeclaredBytes != nil) && len(body) != meta.Bytes || (meta.Schema == Schema || meta.SHA256 != "") && sha != meta.SHA256 {
		return capture.Output{}, meta, fmt.Errorf("%w: %s", ErrCorrupt, filepath.Base(outPath))
	}
	if optional && fields.DeclaredSuccess == nil && meta.Error == "" && err == nil {
		meta.Success = true
	}
	o := meta.output(len(body))
	o.Raw = string(body)
	return o, meta, nil
}

func (meta Sidecar) output(size int) capture.Output {
	o := capture.Output{
		Command: meta.Command, Prompt: cleanPrompt(meta.PromptAfter),
		RecordedPrompts: &capture.Prompts{Before: meta.PromptBefore, After: meta.PromptAfter},
		RecordedAt:      meta.RecordedAt, Duration: time.Duration(meta.DurationMS) * time.Millisecond,
	}
	if !meta.Success {
		o.Failure = legacyCode(meta.Error, size > 0)
	}
	return o
}

// legacyCode maps a stored error to a failure code; earlier layouts used
// connector session codes.
func legacyCode(code string, partial bool) failure.Code {
	var c failure.Code
	if err := c.UnmarshalText([]byte(code)); err == nil && c != failure.CodeUnset {
		return c
	}
	switch code {
	case "deadline_exceeded":
		return failure.CodeTimeout
	case "command_failed":
		return failure.CodeRejected
	case "session_scope_ended":
		return failure.CodeClosed
	case "":
		if partial {
			return failure.CodeIncomplete
		}
		return failure.CodeRejected
	}
	return failure.CodeInternal
}

func cleanPrompt(p string) string { return strings.TrimSpace(strings.ReplaceAll(p, "\x00", "")) }

// WriteDir atomically replaces dir with the capture.
func WriteDir(ctx context.Context, dir string, c capture.Capture) error {
	return writeGeneration(ctx, dir, func(staging string) error {
		for i, o := range c.Outputs {
			base := filepath.Join(staging, outputName(i+1, o.Command))
			if err := writeOutput(ctx, base, c.Prompt, c.DeviceKey, o); err != nil {
				return err
			}
		}
		return nil
	})
}

// writeGeneration publishes the prepared directory and keeps the previous
// generation readable if preparing any of its command pairs fails.
func writeGeneration(ctx context.Context, dir string, prepare func(string) error) (err error) {
	if err := disk.PrepareDir(filepath.Dir(dir)); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(dir), "."+filepath.Base(dir)+".")
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(staging)
		}
	}()
	if err := prepare(staging); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := disk.SyncDir(staging); err != nil {
		return fmt.Errorf("snapshot: sync: %w", err)
	}
	return replaceDir(staging, dir)
}

func outputName(n int, command string) string {
	return fmt.Sprintf("%02d-%s", n, fileName(command))
}

func writeOutput(ctx context.Context, base, prompt, deviceKey string, o capture.Output) error {
	if len(o.Raw) > MaxOutput {
		return fmt.Errorf("snapshot: output of %q exceeds %d bytes", o.Command, MaxOutput)
	}
	p := o.Prompt
	if p == "" {
		p = prompt
	}
	before, after := p, p
	if o.RecordedPrompts != nil {
		before, after = o.RecordedPrompts.Before, o.RecordedPrompts.After
	}
	meta := Sidecar{
		Schema: Schema, DeviceKey: deviceKey, Command: o.Command, Success: o.OK(), DurationMS: o.Duration.Milliseconds(),
		Bytes: len(o.Raw), SHA256: string(evidence.DigestString(o.Raw)), PromptBefore: before, PromptAfter: after,
		RecordedAt: o.RecordedAt.UTC(), Error: string(o.Failure),
	}
	body, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	if _, err := disk.WriteFile(ctx, base+".txt", []byte(o.Raw)); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	if _, err := disk.WriteFile(ctx, base+".json", body); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	return nil
}

// replaceDir swaps staging into dir, keeping the old directory as
// "<dir>.old" until the swap succeeds.
func replaceDir(staging, dir string) error {
	old := ""
	if _, err := os.Stat(dir); err == nil {
		old = dir + ".old"
		if err := os.RemoveAll(old); err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
		if err := os.Rename(dir, old); err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
	}
	if err := os.Rename(staging, dir); err != nil {
		if old != "" {
			_ = os.Rename(old, dir)
		}
		return fmt.Errorf("snapshot: %w", err)
	}
	if err := disk.SyncDir(filepath.Dir(dir)); err != nil {
		return fmt.Errorf("snapshot: sync: %w", err)
	}
	if old != "" {
		_ = os.RemoveAll(old)
	}
	return nil
}

// fileName keeps the layout's readable names: runs of spaces become one
// "-", other unsafe bytes become "-". The NN- prefix keeps names unique.
func fileName(command string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '-'
	}, strings.Join(strings.Fields(command), " "))
	if len(name) > 100 {
		name = name[:100]
	}
	return name
}

func leftover(name string) bool {
	if ip, ok := strings.CutSuffix(name, ".old"); ok {
		_, err := netip.ParseAddr(ip)
		return err == nil
	}
	rest, ok := strings.CutPrefix(name, ".")
	if !ok {
		return false
	}
	i := strings.LastIndex(rest, ".")
	if i <= 0 || i == len(rest)-1 {
		return false
	}
	for _, r := range rest[i+1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	_, err := netip.ParseAddr(rest[:i])
	return err == nil
}
