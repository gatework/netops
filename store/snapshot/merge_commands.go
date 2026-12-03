package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/gatework/netops/capture"
	"github.com/gatework/netops/store/disk"
)

// MergeCommands persists the winning observations for fresh's commands. It
// publishes their sidecars and bodies together and shares unchanged files with
// the previous generation without reading their bodies.
func (s *Store) MergeCommands(ctx context.Context, fresh capture.Capture) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !fresh.Host.IsValid() || strings.ContainsAny(fresh.Host.Zone(), `/\`) {
		return errors.New("snapshot: invalid capture host")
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

	return mergeCommandFiles(ctx, s.dir(fresh.Host), fresh)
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

func mergeCommandFiles(ctx context.Context, dir string, fresh capture.Capture) error {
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
	old, replaced, err := selectedOutputs(ctx, source, entries, files, answers, fresh.DeviceKey)
	if errors.Is(err, errDeviceChanged) {
		return WriteDir(ctx, dir, fresh)
	}
	if err != nil {
		return err
	}
	merged := old.Merge(fresh)
	updates := merged.Outputs[:0]
	for _, o := range merged.Outputs {
		if prev, ok := files[o.Command]; ok && prev.output == o {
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
		used, err := linkUnchanged(ctx, source, staging, entries, replaced)
		if err != nil {
			return err
		}
		next := len(used) + 1
		for _, o := range updates {
			base := files[o.Command].base
			if base == "" {
				for used[fmt.Sprintf("%02d", next)] {
					next++
				}
				base = outputName(next, o.Command)
				next++
			}
			if err := writeOutput(ctx, filepath.Join(staging, base), merged.Prompt, merged.DeviceKey, o); err != nil {
				return err
			}
		}
		return nil
	})
}

// linkUnchanged preserves untouched files and reserves their numeric prefixes.
func linkUnchanged(ctx context.Context, source, staging string, entries []os.DirEntry, replaced map[string]bool) (map[string]bool, error) {
	used := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		prefix, _, _ := strings.Cut(name, "-")
		used[prefix] = true
		if !replaced[name] {
			if err := os.Link(filepath.Join(source, name), filepath.Join(staging, name)); err != nil {
				return nil, err
			}
		}
	}
	return used, nil
}

var errDeviceChanged = errors.New("snapshot: device identity changed")

func selectedOutputs(ctx context.Context, dir string, entries []os.DirEntry, files map[string]commandFile, answers map[string]bool, key string) (capture.Capture, map[string]bool, error) {
	old := capture.Capture{DeviceKey: key}
	replaced := map[string]bool{}
	keep := func(cmd string) bool {
		_, selected := answers[cmd]
		return selected
	}
	for _, entry := range entries {
		base, sidecar := strings.CutSuffix(entry.Name(), ".json")
		if !sidecar {
			continue
		}
		o, meta, err := readOutput(ctx, filepath.Join(dir, entry.Name()), keep, false)
		if meta.Command != "" && meta.DeviceKey != key {
			return capture.Capture{}, nil, errDeviceChanged
		}
		if p := cleanPrompt(meta.PromptAfter); p != "" {
			old.Prompt = p
		}
		switch {
		case errors.Is(err, errSkipped):
			continue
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
		replaced[entry.Name()], replaced[base+".output"], replaced[base+".txt"] = true, true, true
	}
	return old, replaced, nil
}
