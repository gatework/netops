package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/capture"
	"github.com/gatework/netops/v2/store/disk"
)

// MergeCommands persists the winning observations for fresh's commands. It
// publishes their sidecars and bodies together and shares unchanged files with
// the previous generation without reading their bodies.
func (s *Store) MergeCommands(ctx context.Context, fresh capture.Capture) error {
	_, err := s.MergeCommandsReport(ctx, fresh)
	return err
}

// MergeCommandsReport commits a selective update and returns the winning
// decisions made under the generation lock, in input order.
func (s *Store) MergeCommandsReport(ctx context.Context, fresh capture.Capture) (cache.MergeReport, error) {
	report := newReport(fresh)
	if err := s.mergeCommands(ctx, fresh, report); err != nil {
		return failed(report), err
	}
	return report, nil
}

func (s *Store) mergeCommands(ctx context.Context, fresh capture.Capture, report cache.MergeReport) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.bind(&fresh); err != nil {
		return err
	}
	if fresh.Empty() {
		return nil
	}
	// Full merges and imports hold the writer lock across their read and save.
	writer, err := s.Lock(ctx, fresh.Host)
	if err != nil {
		return err
	}
	defer writer.Close()
	lock, err := s.lockCapture(ctx, fresh.Host)
	if err != nil {
		return err
	}
	defer lock.Close()

	return s.mergeCommandFiles(ctx, s.dir(fresh.Host), fresh, report)
}

// commandDirectory also locates the surviving generation after an interrupted swap.
func commandDirectory(dir string) (string, []os.DirEntry, error) {
	for _, path := range []string{dir, dir + ".old"} {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if !info.IsDir() {
			return "", nil, fmt.Errorf("%w: %s is not a capture directory", disk.ErrUnsafe, filepath.Base(path))
		}
		entries, err := os.ReadDir(path)
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				return "", nil, fmt.Errorf("%w: %s is not a regular file", disk.ErrUnsafe, entry.Name())
			}
		}
		return path, entries, err
	}
	return "", nil, nil
}

type commandFile struct {
	base   string
	output capture.Output
}

func (s *Store) mergeCommandFiles(ctx context.Context, dir string, fresh capture.Capture, report cache.MergeReport) error {
	source, entries, err := commandDirectory(dir)
	if err != nil {
		return err
	}
	answers := make(map[string]bool, len(fresh.Outputs))
	for _, o := range fresh.Outputs {
		if o.Command == "" {
			return errors.New("snapshot: empty command")
		}
		answers[o.Command] = answers[o.Command] || o.OK()
	}
	files := make(map[string]commandFile, len(answers))
	rows, err := commandReceipts(ctx, source, entries, fresh.Host, readOptions{stored: true, key: s.key})
	if err != nil {
		return err
	}
	old, replaced, err := selectedOutputs(ctx, rows, files, answers, fresh)
	if errors.Is(err, errDeviceChanged) {
		return WriteDir(ctx, dir, fresh)
	}
	if err != nil {
		return err
	}
	merged := old.Merge(fresh)
	classify(report, old, fresh, merged)
	updates := merged.Outputs[:0]
	for _, o := range merged.Outputs {
		if prev, ok := files[o.Command]; ok && sameOutput(prev.output, o) {
			delete(replaced, prev.base+".json")
			delete(replaced, prev.base+".output")
			delete(replaced, prev.base+".txt")
		} else {
			updates = append(updates, o)
		}
	}
	if len(updates) == 0 && len(replaced) == 0 {
		return ctx.Err()
	}
	return writeGeneration(ctx, dir, func(staging string) error {
		if err := linkUnchanged(ctx, source, staging, entries, replaced); err != nil {
			return err
		}
		// A previous merge can leave holes when repeated commands collapse.
		next := 1
		if len(rows) > 0 {
			next = rows[len(rows)-1].Sequence + 1
		}
		for _, o := range updates {
			base := files[o.Command].base
			if base == "" {
				base = outputName(next, o.Command)
				next++
			}
			if err := writeOutput(ctx, filepath.Join(staging, base), merged, o, exportScope{}); err != nil {
				return err
			}
		}
		return nil
	})
}

// linkUnchanged preserves untouched files.
func linkUnchanged(ctx context.Context, source, staging string, entries []os.DirEntry, replaced map[string]bool) error {
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !replaced[name] {
			if err := os.Link(filepath.Join(source, name), filepath.Join(staging, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

var errDeviceChanged = errors.New("snapshot: device identity changed")

func selectedOutputs(ctx context.Context, rows []commandReceipt, files map[string]commandFile, answers map[string]bool, fresh capture.Capture) (capture.Capture, map[string]bool, error) {
	old := capture.Capture{Host: fresh.Host, DeviceKey: fresh.DeviceKey}
	replaced := map[string]bool{}
	for _, row := range rows {
		if row.DeviceKey != old.DeviceKey {
			return capture.Capture{}, nil, errDeviceChanged
		}
		if p := cleanPrompt(row.PromptAfter); p != "" {
			old.Prompt = p
		}
		if _, selected := answers[row.Command]; !selected {
			continue
		}
		base := strings.TrimSuffix(filepath.Base(row.path), ".json")
		o, meta, err := readOutputBody(ctx, row.path, row.sidecarFields, false)
		switch {
		case err == nil:
			old.Outputs = append(old.Outputs, o)
		case answers[meta.Command] && (errors.Is(err, ErrCorrupt) || errors.Is(err, fs.ErrNotExist)):
			// A verified new answer can repair a known command's missing or corrupt body.
		default:
			return capture.Capture{}, nil, err
		}
		if _, exists := files[meta.Command]; !exists {
			files[meta.Command] = commandFile{base: base, output: o}
		}
		replaced[base+".json"], replaced[base+".output"], replaced[base+".txt"] = true, true, true
	}
	return old, replaced, nil
}
