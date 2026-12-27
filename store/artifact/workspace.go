// Package artifact stages operator inputs and publishes completed outputs under a confined artifact root.
package artifact

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gatework/netops/v2/internal/layout"
	"github.com/gatework/netops/v2/store/disk"
)

// InputKind specifies exactly which filesystem object an operation accepts.
type InputKind uint8

const (
	// FileOnly accepts a regular file.
	FileOnly InputKind = iota
	// DirectoryOnly accepts a directory tree.
	DirectoryOnly
	// FileOrDirectory accepts either input shape.
	FileOrDirectory
)

// DefaultByteLimit is the input budget for uploaded artifacts.
const DefaultByteLimit int64 = 256 << 20

// Options preserves each producer's established input and timestamp policies.
type Options struct {
	// MaxFiles limits the number of distinct files across all inputs. Zero uses
	// the default ceiling of 8192 entries visited during directory traversal.
	MaxFiles int
	// PreserveTimes retains source file modification times after copying files.
	PreserveTimes bool
}

// Workspace owns one invocation's staged files. Its methods are used sequentially.
type Workspace struct {
	root, producer, work string
	options              Options
	source               *os.Root
	budget               inputBudget
	output               bool
}

type inputBudget struct {
	bytes          int64
	entries, files int
}

// New creates a lazy workspace. Merely constructing it does not touch disk.
func New(root, producer string, options Options) *Workspace {
	return &Workspace{root: root, producer: producer, options: options}
}

// WorkDir returns the private directory once allocated.
func (w *Workspace) WorkDir() string {
	if w == nil {
		return ""
	}
	return w.work
}

// HasOutput reports whether the operation requested a directory for generated files.
func (w *Workspace) HasOutput() bool { return w != nil && w.output }

// EnsureWork allocates private scratch space on first use.
func (w *Workspace) EnsureWork() error {
	if w.work != "" {
		return nil
	}
	if !filepath.IsAbs(w.root) || !ValidRef(w.producer) || strings.Contains(w.producer, "/") {
		return errors.New("invalid artifact workspace")
	}
	var base string
	if e, ok := layout.FromArea(w.root, "artifacts"); ok {
		m := layout.Module{Environment: e, Name: w.producer}
		base = filepath.Join(m.Run(), "tmp")
		// Linked artifact staging can precede the native module preflight.
		// Check each component before descending into it.
		for _, dir := range []string{e.Dir, filepath.Dir(m.Run()), m.Run(), base} {
			if err := disk.PrepareDir(dir); err != nil {
				return err
			}
		}
	}
	dir, err := os.MkdirTemp(base, w.producer+"-operation-")
	if err == nil {
		w.work = dir
	}
	return err
}

// Close releases handles and removes only the invocation's private scratch space.
func (w *Workspace) Close() {
	if w == nil {
		return
	}
	if w.source != nil {
		_ = w.source.Close()
	}
	if w.work != "" {
		_ = os.RemoveAll(w.work)
		w.work = ""
	}
	w.source = nil
	w.output = false
	w.budget = inputBudget{}
}

func openRoot(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid artifact directory")
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	actual, err := r.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		_ = r.Close()
		return nil, errors.New("artifact directory changed")
	}
	return r, nil
}

// ValidRef reports whether ref is a non-hidden, relative slash-separated artifact reference.
func ValidRef(ref string) bool {
	if !fs.ValidPath(ref) || !filepath.IsLocal(ref) || strings.ContainsAny(ref, "\\\r\n\x00") {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

// Stage copies an input into the shared input tree of this invocation. Sibling
// references remain adjacent, and repeated regular-file references reuse their copy.
func (w *Workspace) Stage(ctx context.Context, ref string, kind InputKind) (string, error) {
	return w.stage(ctx, ref, kind, false)
}

// StageIsolated stages an independent input with its own directory and byte budget.
func (w *Workspace) StageIsolated(ctx context.Context, ref string, kind InputKind) (string, error) {
	return w.stage(ctx, ref, kind, true)
}

func (w *Workspace) stage(ctx context.Context, ref string, kind InputKind, isolated bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !ValidRef(ref) {
		return "", errors.New("invalid artifact reference")
	}
	if err := w.EnsureWork(); err != nil {
		return "", err
	}
	if w.source == nil {
		root, err := openRoot(w.root)
		if err != nil {
			return "", err
		}
		w.source = root
	}
	for parent := path.Dir(ref); parent != "."; parent = path.Dir(parent) {
		info, err := w.source.Lstat(parent)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", errors.New("invalid artifact parent")
		}
	}
	info, err := w.source.Lstat(ref)
	if err != nil {
		return "", err
	}
	if !kind.accepts(info) {
		return "", errors.New("wrong artifact type")
	}
	budget := &w.budget
	dir := filepath.Join(w.work, "in")
	if isolated {
		budget = &inputBudget{}
		dir, err = os.MkdirTemp(w.work, "input-")
		if err != nil {
			return "", err
		}
	}
	local := filepath.Join(dir, filepath.FromSlash(ref))
	if !info.IsDir() {
		if err := w.stageFile(ctx, ref, local, budget); err != nil {
			return "", err
		}
		return local, nil
	}
	err = fs.WalkDir(w.source.FS(), ref, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		budget.entries++
		if !ValidRef(name) || (w.options.MaxFiles == 0 && budget.entries > 8192) {
			return errors.New("invalid nested artifact")
		}
		dest := filepath.Join(dir, filepath.FromSlash(name))
		if entry.IsDir() {
			return os.MkdirAll(dest, 0700)
		} // #nosec G122 -- destination is inside the invocation's private staging tree.
		return w.stageFile(ctx, name, dest, budget)
	})
	if err != nil {
		return "", err
	}
	return local, nil
}

func (k InputKind) accepts(info fs.FileInfo) bool {
	switch k {
	case FileOnly:
		return info.Mode().IsRegular()
	case DirectoryOnly:
		return info.IsDir()
	case FileOrDirectory:
		return info.IsDir() || info.Mode().IsRegular()
	default:
		return false
	}
}

func (w *Workspace) stageFile(ctx context.Context, ref, dest string, budget *inputBudget) error {
	if _, err := os.Stat(dest); err == nil {
		return nil
	}
	info, err := w.source.Lstat(ref)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected regular artifact")
	}
	src, err := w.source.Open(ref)
	if err != nil {
		return err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return err
	}
	remaining := DefaultByteLimit - budget.bytes
	if !os.SameFile(info, st) || st.Size() > remaining || (w.options.MaxFiles > 0 && budget.files >= w.options.MaxFiles) {
		return errors.New("artifact limit exceeded")
	}
	if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	n, err := copyFile(ctx, out, src, remaining)
	if err == nil && w.options.PreserveTimes {
		err = os.Chtimes(dest, st.ModTime(), st.ModTime())
	}
	if err != nil {
		_ = os.Remove(dest)
		return err
	}
	budget.bytes += n
	budget.files++
	return nil
}
