package cachecmd

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/gatework/netops/config"
	"github.com/gatework/netops/store"
	"github.com/gatework/netops/store/archive"
	"github.com/gatework/netops/store/backup"
	"github.com/gatework/netops/store/snapshot"
)

func (s Scope) importEvidence(ctx context.Context, src string, preview bool) (snapshot.ImportResult, string, error) {
	dirs, err := snapshot.List(src)
	if err != nil {
		return snapshot.ImportResult{}, "", err
	}
	if len(dirs) > 0 {
		result, err := snapshot.NewFleet(s.Profile.CacheDir, s.Members).Import(ctx, src, preview)
		return result, "runtime", err
	}
	dir, err := backup.Open(ctx, src)
	if err != nil {
		return snapshot.ImportResult{}, "", err
	}
	if dir.Counts().Selected == 0 {
		return snapshot.ImportResult{}, "", fmt.Errorf("目录中没有设备运行回显或配置备份")
	}
	var result snapshot.ImportResult
	var failures []error
	for _, r := range dir.Records() {
		if err := ctx.Err(); err != nil {
			return result, "configuration", err
		}
		target, ok := s.Members.ByAddr(r.Host)
		if !ok {
			result.Skipped = append(result.Skipped, r.Host)
			continue
		}
		result.Devices++
		if !r.Matches(target) || r.Status != backup.StatusAvailable {
			failures = append(failures, fmt.Errorf("%s: incompatible identity or unavailable backup (%s)", target.ID, r.Status))
			continue
		}
		text, at, ok, err := dir.Read(ctx, r.Host, archive.MaxConfig)
		if err == nil && (!ok || text == "" || !utf8.ValidString(text)) {
			err = fmt.Errorf("no readable text configuration")
		}
		if err == nil {
			var changed bool
			changed, err = archive.Import(ctx, s.configRoot(), config.Backup{Device: store.DeviceKey(target, target.Labels["view"]), Text: text, At: at, Source: "backup"}, preview)
			if changed {
				result.Updated++
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", target.ID, err))
		}
	}
	return result, "configuration", errors.Join(failures...)
}
