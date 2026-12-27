package recording

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gatework/netops/v2/store/disk"
)

var (
	unsafeChar = regexp.MustCompile(`[^a-zA-Z0-9_.-]`)
	transcript = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}_[0-9]{6}_[A-Z2-7]{26}\.(log|cast|jsonl)$`)
)

func files(root string, age time.Duration) sink {
	var once sync.Once
	return func(id, label, format string, started time.Time) (io.WriteCloser, error) {
		if err := disk.PrepareDir(root); err != nil {
			return nil, err
		}
		if age > 0 {
			once.Do(func() { prune(root, started.Add(-age)) })
		}
		day := filepath.Join(root, started.Format(time.DateOnly))
		if err := disk.PrepareDir(day); err != nil {
			return nil, err
		}
		info, err := os.Lstat(day)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			return nil, ErrWrite
		}
		safe := strings.Trim(unsafeChar.ReplaceAllString(label[:min(64, len(label))], "_"), ".")
		if safe == "" {
			safe = "session"
		}
		name := fmt.Sprintf("%s_%s_%s.%s", safe, started.Format("150405"), id, format)
		return os.OpenFile(filepath.Join(day, name), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	}
}

// A custom directory can contain unrelated entries. Never recursively delete
// it or follow date-named symlinks when removing expired transcripts.
func prune(root string, cutoff time.Time) {
	days, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, day := range days {
		date, err := time.ParseInLocation(time.DateOnly, day.Name(), cutoff.Location())
		if err != nil || !day.IsDir() || !date.AddDate(0, 0, 1).Before(cutoff) {
			continue
		}
		dir := filepath.Join(root, day.Name())
		if disk.CheckPrivate(dir) != nil {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.Type().IsRegular() && transcript.MatchString(entry.Name()) {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
}
