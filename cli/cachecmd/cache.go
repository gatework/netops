// Package cachecmd provides operator commands for environment-scoped runtime evidence.
package cachecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/inventory"
	"github.com/gatework/netops/v2/store/snapshot"
	"github.com/gatework/netops/v2/term"
)

// ErrPartial indicates a completed import with unavailable evidence or a cache update failure.
var ErrPartial = fmt.Errorf("%w: 部分设备证据不可用或缓存更新失败", cli.ErrNoData)

// Scope identifies the environment and devices visible to a cache operation.
type Scope struct {
	Profile bootstrap.Environment
	Members *device.Inventory
}

// Open reads the local inventory and limits it to the operator selection and supported devices.
func Open(ctx context.Context, profile bootstrap.Environment, selection device.Selector, supports func(device.Device) bool) (Scope, error) {
	inv, err := inventory.ReadFile(ctx, profile.Inventory)
	if err != nil {
		return Scope{}, err
	}
	var targets []device.Device
	for _, d := range inv.Select(selection) {
		if supports == nil || supports(d) {
			targets = append(targets, d)
		}
	}
	selected, _ := device.New(targets)
	return Scope{Profile: profile, Members: selected}, nil
}

// Command uses the application's settings and selectors to resolve its local cache.
func Command(resolve func(*cobra.Command) (Scope, error)) *cobra.Command {
	parent := &cobra.Command{Use: "cache", Short: "管理环境中的配置备份与运行回显"}
	var preview bool
	imp := &cobra.Command{Use: "import DIR", Short: "按设备清单导入配置备份或运行回显", Args: func(cmd *cobra.Command, args []string) error {
		if err := cobra.ExactArgs(1)(cmd, args); err != nil {
			return err
		}
		info, err := os.Stat(args[0])
		if err != nil {
			return fmt.Errorf("无法打开导入目录 %q: %w", args[0], err)
		}
		if !info.IsDir() {
			return fmt.Errorf("导入来源需要一个目录: %q", args[0])
		}
		return nil
	}, RunE: func(cmd *cobra.Command, args []string) error {
		scope, err := resolve(cmd)
		if err != nil {
			return err
		}
		return scope.Import(cmd, args[0], preview)
	}}
	imp.Flags().BoolVar(&preview, "dry-run", false, "仅预览导入结果")
	status := &cobra.Command{Use: "status", Short: "显示所选设备的缓存覆盖与最近采集状态", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		scope, err := resolve(cmd)
		if err != nil {
			return err
		}
		return scope.Status(cmd)
	}}
	parent.AddCommand(imp, status)
	return parent
}

// Import merges runtime evidence and reports the result using the command's output settings.
func (s Scope) Import(cmd *cobra.Command, src string, preview bool) error {
	result, set, importErr := snapshot.ImportSet(cmd.Context(), s.Profile.CacheDir, s.Profile.Name, s.Members, src, preview)
	if set == nil {
		return importErr
	}
	if importErr != nil {
		importErr = fmt.Errorf("%w: %w", ErrPartial, importErr)
	}
	doc := struct {
		snapshot.ImportResult

		Environment string            `json:"environment"`
		Kind        string            `json:"kind"`
		Snapshot    string            `json:"snapshot"`
		Members     []snapshot.Member `json:"members"`
		DryRun      bool              `json:"dry_run"`
	}{ImportResult: result, Environment: s.Profile.Name, DryRun: preview, Kind: set.Manifest.Kind, Snapshot: set.ID, Members: set.Manifest.Members}
	if jsonOutput(cmd) {
		return errors.Join(importErr, cli.WriteCommandResult(cmd, doc, nil))
	}
	action := "已更新"
	if preview {
		action = "预计更新"
	}
	return errors.Join(importErr, term.Printf(cmd.OutOrStdout(), "环境 %s，快照 %s，读取 %d 台，%s %d 台，跳过 %d 台\n", s.Profile.Name, set.ID, result.Devices, action, result.Updated, len(result.Skipped)))
}

func jsonOutput(cmd *cobra.Command) bool { enabled, _ := cmd.Flags().GetBool("json"); return enabled }

type deviceStatus struct {
	ConfigurationAttempt *cache.Status `json:"configuration_attempt,omitempty"`
	Configuration        *archive.Head `json:"configuration,omitempty"`
	ID                   string        `json:"device"`
	Answers              int           `json:"answers"`
	RecordedAt           time.Time     `json:"recorded_at,omitzero"`
	Attempt              *cache.Status `json:"attempt,omitempty"`
}

// Status reports cached command coverage and last acquisition attempts.
func (s Scope) Status(cmd *cobra.Command) error {
	f := snapshot.NewFleet(s.Profile.CacheDir, s.Members)
	a, err := archive.OpenExisting(s.configRoot())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	rows := make([]deviceStatus, 0)
	for _, d := range s.Members.All() {
		c, _, err := f.Load(cmd.Context(), d.Mgmt)
		if err != nil {
			return err
		}
		row := deviceStatus{ID: d.ID, RecordedAt: c.RecordedAt()}
		if a != nil {
			head, attempt, err := a.Status(cmd.Context(), store.DeviceKey(d, d.Labels["view"]))
			if err == nil {
				row.Configuration, row.ConfigurationAttempt = head, cache.StatusForReport(attempt)
			} else if !errors.Is(err, archive.ErrNotFound) {
				return err
			}
		}
		for _, out := range c.Outputs {
			if out.OK() {
				row.Answers++
			}
		}
		st, ok, err := f.Status(cmd.Context(), d.Mgmt)
		if err != nil {
			return err
		}
		if ok {
			row.Attempt = cache.StatusForReport(&st)
		}
		rows = append(rows, row)
	}
	if jsonOutput(cmd) {
		return cli.WriteCommandResult(cmd, struct {
			Environment string         `json:"environment"`
			Devices     []deviceStatus `json:"devices"`
		}{s.Profile.Name, rows}, nil)
	}
	return renderStatus(cmd.OutOrStdout(), s.Profile.Name, rows)
}

func renderStatus(w io.Writer, environment string, rows []deviceStatus) error {
	if err := term.Printf(w, "环境 %s，设备 %d 台\n", environment, len(rows)); err != nil {
		return err
	}
	table := term.NewTable("设备", "成功回显", "采集时间", "配置观测时间", "最近失败", "配置刷新时间", "配置刷新失败")
	for _, row := range rows {
		at, reason := "—", "—"
		if !row.RecordedAt.IsZero() {
			at = row.RecordedAt.Format(time.RFC3339)
		}
		if row.Attempt != nil && row.Attempt.Failed() {
			reason = string(row.Attempt.Failure)
		}
		configAt := "—"
		if row.Configuration != nil {
			configAt = row.Configuration.Checked.Format(time.RFC3339)
		}
		attemptAt, configReason := "—", "—"
		if st := row.ConfigurationAttempt; st != nil {
			attemptAt = st.LastAttempt.Format(time.RFC3339)
			if st.Failed() {
				configReason = string(st.Failure)
			}
		}
		table.Add(row.ID, fmt.Sprint(row.Answers), at, configAt, reason, attemptAt, configReason)
	}
	_, err := table.Render(w, 0)
	return err
}

func (s Scope) configRoot() string { return filepath.Join(s.Profile.CacheDir, "configurations") }
