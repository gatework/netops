package artifact

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// CreateOutputDir allocates a private directory for the CLI's output bundle.
func (w *Workspace) CreateOutputDir() (string, error) {
	if err := w.EnsureWork(); err != nil {
		return "", err
	}
	dir := filepath.Join(w.work, "out")
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	w.output = true
	return dir, nil
}

// PublishDirectory publishes the generated non-hidden files in one renamed
// directory. Each returned file reference includes the published directory name.
func (w *Workspace) PublishDirectory(ctx context.Context) (string, []string, error) {
	if !w.HasOutput() {
		return "", nil, errors.New("no output directory")
	}
	root, err := w.publishRoot(ctx)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	name := w.producer + "-" + rand.Text()
	stage := "." + name
	if err = root.Mkdir(stage, 0700); err != nil {
		return "", nil, err
	}
	defer func() { _ = root.RemoveAll(stage) }()
	source, err := openRoot(filepath.Join(w.work, "out"))
	if err != nil {
		return "", nil, err
	}
	defer source.Close()
	var files []string
	err = fs.WalkDir(source.FS(), ".", func(relative string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if relative == "." {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		dest := path.Join(stage, relative)
		if entry.IsDir() {
			return root.Mkdir(dest, 0700)
		}
		if err := w.copyOutput(ctx, source, relative, root, dest, -1); err != nil {
			return err
		}
		files = append(files, path.Join(name, relative))
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if len(files) == 0 {
		return "", []string{}, nil
	}
	if err = ctx.Err(); err == nil {
		err = root.Rename(stage, name)
	}
	if err != nil {
		return "", nil, err
	}
	return name, files, nil
}

// PublishFile publishes a scratch file under a unique flat reference, keeping
// its basename as a suffix, as used by telemetry report exports.
func (w *Workspace) PublishFile(ctx context.Context, name string) (string, error) {
	return w.publishFile(ctx, name, false)
}

// PublishNamedFile publishes a file in a unique directory, retaining its original
// basename for consumers of named configuration artifacts. Its size is bounded.
func (w *Workspace) PublishNamedFile(ctx context.Context, name string) (string, error) {
	return w.publishFile(ctx, name, true)
}

func (w *Workspace) publishFile(ctx context.Context, name string, grouped bool) (string, error) {
	if !ValidRef(name) || path.Base(name) != name || w.WorkDir() == "" {
		return "", errors.New("invalid output file")
	}
	root, err := w.publishRoot(ctx)
	if err != nil {
		return "", err
	}
	defer root.Close()
	source, err := openRoot(w.work)
	if err != nil {
		return "", err
	}
	defer source.Close()
	ref := w.producer + "-" + rand.Text()
	if !grouped {
		ref += "-" + name
	}
	stage := "." + ref
	dst, final := stage, ref
	limit := int64(-1)
	if grouped {
		if err = root.Mkdir(stage, 0700); err != nil {
			return "", err
		}
		dst, final = path.Join(stage, name), path.Join(ref, name)
		limit = DefaultByteLimit
	}
	defer func() { _ = root.RemoveAll(stage) }()
	if err = w.copyOutput(ctx, source, name, root, dst, limit); err != nil {
		return "", err
	}
	if err = ctx.Err(); err == nil {
		err = root.Rename(stage, ref)
	}
	if err != nil {
		return "", err
	}
	return final, nil
}

func (w *Workspace) publishRoot(ctx context.Context) (*os.Root, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(w.root, 0700); err != nil {
		return nil, err
	}
	return openRoot(w.root)
}

func (w *Workspace) copyOutput(ctx context.Context, source *os.Root, name string, root *os.Root, dest string, limit int64) error {
	info, err := source.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("unexpected output form")
	}
	src, err := source.Open(name)
	if err != nil {
		return err
	}
	defer src.Close()
	actual, err := src.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(actual, info) || (limit >= 0 && info.Size() > limit) {
		return errors.New("invalid output file")
	}
	out, err := root.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = copyFile(ctx, out, src, limit)
	if err == nil && w.options.PreserveTimes {
		err = root.Chtimes(dest, info.ModTime(), info.ModTime())
	}
	return err
}

func copyFile(ctx context.Context, out, src *os.File, limit int64) (int64, error) {
	reader := io.Reader(src)
	if limit >= 0 {
		reader = io.LimitReader(src, limit+1)
	}
	stop := context.AfterFunc(ctx, func() { _ = src.Close() })
	n, err := io.Copy(out, reader)
	stop()
	err = errors.Join(err, out.Close(), ctx.Err())
	if limit >= 0 && n > limit {
		err = errors.Join(err, errors.New("artifact limit exceeded"))
	}
	return n, err
}
