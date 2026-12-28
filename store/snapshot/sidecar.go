package snapshot

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/store/disk"
)

// Sidecar describes one stored output. Field names follow the
// net-connector batch layout.
type Sidecar struct {
	Count        int                     `json:"command_count,omitempty"`
	Environment  string                  `json:"environment,omitempty"`
	View         string                  `json:"view,omitempty"`
	CollectionID string                  `json:"collection_id,omitempty"`
	Identity     evidence.IdentityStatus `json:"identity,omitempty"`
	Host         netip.Addr              `json:"host,omitzero"`
	Sequence     int                     `json:"sequence,omitempty"`
	DeviceKey    string                  `json:"device_key,omitempty"`
	Schema       int                     `json:"schema,omitempty"`
	Command      string                  `json:"command"`
	Success      bool                    `json:"success"`
	DurationMS   int64                   `json:"duration_ms"`
	Bytes        int                     `json:"bytes"`
	SHA256       string                  `json:"sha256"`
	PromptBefore string                  `json:"prompt_before,omitempty"`
	PromptAfter  string                  `json:"prompt_after,omitempty"`
	RecordedAt   time.Time               `json:"recorded_at"`
	Error        string                  `json:"error,omitempty"`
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
	return readCapture(ctx, dir, host, keep, readOptions{})
}

// ReadLegacyDir reads an exported device directory whose unversioned receipts
// may omit the byte count and success flag. Such a receipt needs a body file to
// supply an answer. Declared failures, lengths and digests remain authoritative.
// An export with an arbitrary directory name has an unspecified host.
func ReadLegacyDir(ctx context.Context, dir string, keep func(string) bool) (capture.Capture, error) {
	host, _ := netip.ParseAddr(filepath.Base(dir))
	return readCapture(ctx, dir, host, keep, readOptions{legacy: true})
}

type readOptions struct {
	export exportScope
	stored bool // private stores accept only the current schema
	legacy bool // explicit import permits omitted lengths in unversioned exports
	key    string
}

type commandReceipt struct {
	sidecarFields
	path string
}

func sequence(name string) int {
	prefix, _, _ := strings.Cut(name, "-")
	n, err := strconv.Atoi(prefix)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// Private generations have one .txt per command. Losing a sidecar must
// not silently turn a complete capture into a smaller, successful one.
// Missing bodies are checked when selected so MergeCommands can repair them.
func checkBodies(entries []os.DirEntry) error {
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".output") {
			return ErrCorrupt
		}
		base, ok := strings.CutSuffix(name, ".txt")
		if !ok {
			continue
		}
		_, found := slices.BinarySearchFunc(entries, base+".json", func(e os.DirEntry, name string) int {
			return strings.Compare(e.Name(), name)
		})
		if !found || !entry.Type().IsRegular() {
			return ErrCorrupt
		}
	}
	return nil
}

func (r commandReceipt) sameSet(f sidecarFields) bool {
	return r.DeviceKey == f.DeviceKey && r.Schema == f.Schema && r.Host == f.Host &&
		r.Environment == f.Environment && r.View == f.View && r.Count == f.Count
}

// Verify all identities before filtering commands. Only requested bodies need
// to be opened. Unnumbered external exports retain their directory order.
func commandReceipts(ctx context.Context, dir string, entries []os.DirEntry, host netip.Addr, opt readOptions) ([]commandReceipt, error) {
	if opt.stored {
		if err := checkBodies(entries); err != nil {
			return nil, err
		}
	}
	var rows []commandReceipt
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		if !entry.Type().IsRegular() {
			return nil, ErrCorrupt
		}
		path := filepath.Join(dir, name)
		f, err := decodeSidecar(ctx, path, opt.export.environment != "")
		if err != nil {
			return nil, err
		}
		if f.Host.IsValid() && host.IsValid() && f.Host.Unmap() != host.Unmap() {
			return nil, ErrCorrupt
		}
		if opt.stored && f.Schema != Schema || opt.key != "" && f.DeviceKey != opt.key {
			return nil, ErrCorrupt
		}
		if len(rows) > 0 && !rows[0].sameSet(f) {
			return nil, ErrCorrupt
		}
		if f.Schema == Schema {
			if name != outputName(f.Sequence, f.Command)+".json" {
				return nil, ErrCorrupt
			}
		} else {
			f.Sequence = sequence(name)
		}
		rows = append(rows, commandReceipt{sidecarFields: f, path: path})
	}
	rows, err := orderedReceipts(rows)
	if err != nil {
		return nil, err
	}
	if opt.export.environment != "" {
		return rows, opt.export.validate(rows)
	}
	return rows, nil
}

func (scope exportScope) validate(rows []commandReceipt) error {
	for i, row := range rows {
		if row.Environment != scope.environment || row.View != scope.view || row.Count != len(rows) || row.Sequence != i+1 ||
			row.Success && row.RecordedAt.IsZero() || row.DurationMS < 0 || row.DurationMS > int64(time.Duration(1<<63-1)/time.Millisecond) ||
			(row.Error != "" && !failure.Code(row.Error).Valid()) {
			return ErrCorrupt
		}
	}
	return nil
}

func orderedReceipts(rows []commandReceipt) ([]commandReceipt, error) {
	if slices.ContainsFunc(rows, func(row commandReceipt) bool { return row.Sequence == 0 }) {
		return rows, nil
	}
	slices.SortStableFunc(rows, func(a, b commandReceipt) int { return cmp.Compare(a.Sequence, b.Sequence) })
	for i, row := range rows {
		if row.Schema == Schema && i > 0 && row.Sequence == rows[i-1].Sequence {
			return nil, ErrCorrupt
		}
	}
	return rows, nil
}

func readCapture(ctx context.Context, dir string, host netip.Addr, keep func(string) bool, opt readOptions) (capture.Capture, error) {
	if err := ctx.Err(); err != nil {
		return capture.Capture{}, err
	}
	if host.Zone() != "" {
		return capture.Capture{}, ErrCorrupt
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return capture.Capture{}, fmt.Errorf("snapshot: %w", err)
	}
	rows, err := commandReceipts(ctx, dir, entries, host, opt)
	if err != nil {
		return capture.Capture{}, err
	}
	c := capture.Capture{Host: host.Unmap(), DeviceKey: opt.key, Outputs: make([]capture.Output, 0, len(rows))}
	for _, row := range rows {
		c.DeviceKey = row.DeviceKey
		if keep != nil && !keep(row.Command) {
			continue
		}
		o, meta, err := readOutputBody(ctx, row.path, row.sidecarFields, opt.legacy)
		if err != nil {
			return capture.Capture{}, err
		}
		if p := cleanPrompt(meta.PromptAfter); p != "" {
			c.Prompt = p
		}
		c.Outputs = append(c.Outputs, o)
	}
	return c, ctx.Err()
}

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
	return decodeSidecar(ctx, path, false)
}

func decodeSidecar(ctx context.Context, path string, strict bool) (sidecarFields, error) {
	raw, _, err := disk.ReadFile(ctx, path, maxSidecar)
	if err != nil {
		return sidecarFields{}, fmt.Errorf("snapshot: %s: %w", filepath.Base(path), err)
	}
	var fields sidecarFields
	if err := jsonv2.Unmarshal(raw, &fields, jsonv2.RejectUnknownMembers(strict)); err != nil || strings.TrimSpace(fields.Command) == "" || fields.Schema < 0 || fields.Schema > Schema {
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
	if fields.Schema == 1 && fields.Success && fields.Error != "" {
		return sidecarFields{}, ErrCorrupt
	}
	if fields.Identity != "" && !fields.Identity.Valid() || fields.Identity == evidence.IdentityMatched && fields.CollectionID == "" {
		return sidecarFields{}, ErrCorrupt
	}
	if fields.Schema == Schema && (!fields.Host.IsValid() || fields.Host.Zone() != "" || fields.Host.Is4In6() || fields.Sequence <= 0 ||
		fields.DeclaredBytes == nil || fields.Bytes < 0 || fields.Bytes > MaxOutput || !evidence.Digest(fields.SHA256).Valid() ||
		fields.DeclaredSuccess == nil || fields.Success != (fields.Error == "")) {
		return sidecarFields{}, ErrCorrupt
	}
	return fields, nil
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
	body, sha, err := readBodyFile(ctx, outPath, fields.DeclaredBytes, true)
	if err == nil && strings.HasSuffix(outPath, ".txt") {
		old := strings.TrimSuffix(path, ".json") + ".output"
		_, other, oldErr := readBodyFile(ctx, old, fields.DeclaredBytes, false)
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
		body = ""
		sha = string(evidence.DigestString(""))
	case err != nil:
		return capture.Output{}, meta, fmt.Errorf("snapshot: %s: %w", filepath.Base(outPath), err)
	}
	if meta.Schema != 0 && (fields.DeclaredBytes == nil || fields.DeclaredSuccess == nil) || (!optional || fields.DeclaredBytes != nil) && len(body) != meta.Bytes || (meta.Schema != 0 || meta.SHA256 != "") && sha != meta.SHA256 {
		return capture.Output{}, meta, fmt.Errorf("%w: %s", ErrCorrupt, filepath.Base(outPath))
	}
	if optional && fields.DeclaredSuccess == nil && meta.Error == "" && err == nil {
		meta.Success = true
	}
	o := meta.output(len(body))
	o.Raw = body
	return o, meta, nil
}

func (meta Sidecar) output(size int) capture.Output {
	o := capture.Output{
		CollectionID: meta.CollectionID, Identity: meta.Identity, Command: meta.Command, Prompt: cleanPrompt(meta.PromptAfter),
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

func outputName(n int, command string) string {
	return fmt.Sprintf("%02d-%s", n, fileName(command))
}

func encodeSidecar(base string, c capture.Capture, o capture.Output, scope exportScope) ([]byte, error) {
	if strings.TrimSpace(o.Command) == "" || len(o.Raw) > MaxOutput || o.Identity != "" && !o.Identity.Valid() || o.Identity == evidence.IdentityMatched && o.CollectionID == "" {
		return nil, errors.New("snapshot: missing command or oversized output")
	}
	p := o.Prompt
	if p == "" {
		p = c.Prompt
	}
	before, after := p, p
	if o.RecordedPrompts != nil {
		before, after = o.RecordedPrompts.Before, o.RecordedPrompts.After
	}
	meta := Sidecar{
		CollectionID: o.CollectionID, Identity: o.Identity, Schema: Schema, Host: c.Host.Unmap(), Sequence: sequence(filepath.Base(base)), DeviceKey: c.DeviceKey, Command: o.Command, Success: o.OK(), DurationMS: o.Duration.Milliseconds(),
		Bytes: len(o.Raw), SHA256: string(o.Digest()), PromptBefore: before, PromptAfter: after,
		RecordedAt: o.RecordedAt.UTC(), Error: string(o.Failure),
	}
	if scope.environment != "" {
		if o.OK() && o.RecordedAt.IsZero() || o.Duration < 0 || o.Failure != "" && !o.Failure.Valid() {
			return nil, ErrCorrupt
		}
		meta.Environment, meta.View, meta.Count = scope.environment, scope.view, len(c.Outputs)
	}
	body, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w", err)
	}
	if len(body) > maxSidecar || meta.Sequence == 0 {
		return nil, errors.New("snapshot: invalid command metadata")
	}
	return body, nil
}

// Incremental merges can populate the staging directory with hard links to
// the live generation. Retain replace-by-rename for those callers.
func writeOutput(ctx context.Context, base string, c capture.Capture, o capture.Output, scope exportScope) error {
	body, err := encodeSidecar(base, c, o, scope)
	if err != nil {
		return err
	}
	raw := []byte(o.Raw)
	if _, err := disk.WriteFile(ctx, base+".txt", raw); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	if _, err := disk.WriteFile(ctx, base+".json", body); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	return nil
}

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
