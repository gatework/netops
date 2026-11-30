// Package backup indexes offline device configuration files without modifying them.
package backup

import (
	"cmp"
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
)

// Entry identifies a configuration in its source directory.
type Entry struct {
	Host               netip.Addr
	Name, Vendor, File string
}

// Counts distinguishes selected devices from usable configuration files.
type Counts struct {
	Selected  int `json:"selected"`
	Available int `json:"available"`
	Missing   int `json:"missing"`
	Invalid   int `json:"invalid"`
	Conflicts int `json:"conflicts"`
}

// Directory is an immutable index. Only Read opens configuration bodies.
type Directory struct {
	root    string
	entries []Entry
	byHost  map[netip.Addr]int
	counts  Counts
}

// Counts reports the outcome of indexing the source.
func (d *Directory) Counts() Counts { return d.counts }

// Entries returns a copy of the available records.
func (d *Directory) Entries() []Entry { return slices.Clone(d.entries) }

// Open uses plan.json when present, otherwise the <device>-<address>.txt convention.
func Open(ctx context.Context, dir string) (*Directory, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	d := &Directory{root: root, byHost: make(map[netip.Addr]int)}
	path := filepath.Join(root, "plan.json")
	body, _, err := read(ctx, path, 64<<20)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := d.scan(ctx); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		var plan struct {
			Selected []struct {
				Host, Name, Vendor string
				File               string `json:"backup_filename"`
			}
		}
		if err := json.Unmarshal(body, &plan); err != nil {
			return nil, fmt.Errorf("backup: plan.json: %w", err)
		}
		for _, s := range plan.Selected {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			a, err := netip.ParseAddr(s.Host)
			d.counts.Selected++
			if err != nil || !filepath.IsLocal(s.File) || filepath.Base(s.File) != s.File || strings.Contains(s.File, "\\") {
				d.counts.Invalid++
				continue
			}
			info, err := os.Lstat(filepath.Join(root, s.File))
			if errors.Is(err, fs.ErrNotExist) {
				d.counts.Missing++
				continue
			}
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				d.counts.Invalid++
				continue
			}
			d.add(Entry{a.Unmap(), s.Name, s.Vendor, s.File})
		}
	}
	return d, nil
}

// Read returns the text and modification time from the same open file.
func (d *Directory) Read(ctx context.Context, host netip.Addr, limit int64) (string, time.Time, bool, error) {
	i, ok := d.byHost[host.Unmap()]
	if !ok {
		return "", time.Time{}, false, nil
	}
	b, at, err := read(ctx, filepath.Join(d.root, d.entries[i].File), limit)
	return string(b), at, err == nil, err
}

func (d *Directory) add(e Entry) {
	if _, dup := d.byHost[e.Host]; dup {
		d.counts.Conflicts++
		return
	}
	d.byHost[e.Host] = len(d.entries)
	d.entries = append(d.entries, e)
	d.counts.Available++
}
func (d *Directory) scan(ctx context.Context) error {
	files, err := os.ReadDir(d.root)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		stem, ok := strings.CutSuffix(f.Name(), ".txt")
		if !ok || !f.Type().IsRegular() {
			continue
		}
		i := strings.LastIndexByte(stem, '-')
		if i <= 0 {
			continue
		}
		host, err := netip.ParseAddr(stem[i+1:])
		if err != nil {
			continue
		}
		d.counts.Selected++
		d.add(Entry{Host: host.Unmap(), Name: stem[:i], File: f.Name()})
	}
	return nil
}

func read(ctx context.Context, path string, limit int64) ([]byte, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, time.Time{}, fmt.Errorf("backup: %s is not a regular file within %d bytes", path, limit)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, time.Time{}, fmt.Errorf("backup: %s exceeds %d bytes", path, limit)
	}
	return b, st.ModTime(), cmp.Or(err, ctx.Err())
}
