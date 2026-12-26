package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Prune removes staging and backup directories older than ten minutes,
// left behind by interrupted saves. Busy devices wait for the next pass.
func (s *Store) Prune(now time.Time) (int, error) {
	entries, err := os.ReadDir(s.Root())
	if err != nil {
		return 0, fmt.Errorf("snapshot: %w", err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		host, ok := leftoverHost(e.Name())
		if !ok || s.checkHost(host) != nil {
			continue
		}
		removed, err := s.pruneLeftover(host, e.Name(), now)
		if err != nil {
			return n, fmt.Errorf("snapshot: prune: %w", err)
		}
		if removed {
			n++
		}
	}
	return n, nil
}

func (s *Store) pruneLeftover(host netip.Addr, name string, now time.Time) (bool, error) {
	// Age alone cannot distinguish an abandoned staging directory from a
	// slow writer. Recheck both age and the surviving copy under its lock.
	lock, err := s.root.Lock(context.Background(), captureKey(host), 10*time.Millisecond)
	if errors.Is(err, context.DeadlineExceeded) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer lock.Close()
	path := filepath.Join(s.Root(), name)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() || now.Sub(info.ModTime()) < staleAge {
		return false, nil
	}
	if strings.HasSuffix(name, ".old") {
		current, err := os.Lstat(s.dir(host))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil // the previous generation is the only copy
		}
		if err != nil || !current.IsDir() {
			return false, err
		}
	}
	if err := os.RemoveAll(path); err != nil {
		return false, err
	}
	return true, nil
}

func leftoverHost(name string) (netip.Addr, bool) {
	ip, backup := strings.CutSuffix(name, ".old")
	if !backup {
		rest, ok := strings.CutPrefix(name, ".")
		i := strings.LastIndex(rest, ".")
		if !ok || i <= 0 || i == len(rest)-1 {
			return netip.Addr{}, false
		}
		for _, r := range rest[i+1:] {
			if r < '0' || r > '9' {
				return netip.Addr{}, false
			}
		}
		ip = rest[:i]
	}
	host, err := netip.ParseAddr(ip)
	return host, err == nil && host.Unmap().String() == ip
}
