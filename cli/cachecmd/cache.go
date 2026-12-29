// Package cachecmd provides operator commands for environment-scoped runtime evidence.
package cachecmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cache"
	"github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/collection"
	"github.com/gatework/netops/v2/config"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/inventory"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/archive"
	"github.com/gatework/netops/v2/store/snapshot"
	"github.com/gatework/netops/v2/term"
)

// ErrPartial indicates a completed import with unavailable evidence or a cache update failure.
var ErrPartial = fmt.Errorf("%w: 部分设备证据不可用或缓存更新失败", cli.ErrNoData)

// Scope identifies the environment and devices visible to a cache operation.
type Scope struct {
	Profile bootstrap.Environment
	Members *device.Inventory
	configs *collection.Configurations
}

// Open reads the local inventory and limits it to the operator selection and supported devices.
func Open(ctx context.Context, profile bootstrap.Environment, selection device.Selector, supports func(device.Device) bool) (Scope, error) {
	inv, err := inventory.ReadFile(ctx, profile.Inventory)
	if err != nil {
		return Scope{}, err
	}
	return selectedScope(profile, inv, selection, supports), nil
}

// OpenEnvironment binds status to the same database and archive as offline
// inspection. Inventory is opened once and no live dialer is constructed.
func OpenEnvironment(ctx context.Context, env bootstrap.Env, profile bootstrap.Environment, selection device.Selector, supports func(device.Device) bool) (Scope, error) {
	configs, err := collection.OpenConfigurations(ctx, env, profile, nil)
	if err != nil {
		return Scope{}, err
	}
	scope := selectedScope(profile, configs.Inventory(), selection, supports)
	scope.configs = configs
	return scope, nil
}

func selectedScope(profile bootstrap.Environment, inv *device.Inventory, selection device.Selector, supports func(device.Device) bool) Scope {
	var targets []device.Device
	for _, d := range inv.Select(selection) {
		if supports == nil || supports(d) {
			targets = append(targets, d)
		}
	}
	selected, _ := device.New(targets)
	return Scope{Profile: profile, Members: selected}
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
	result, set, importErr := snapshot.ImportSetAt(cmd.Context(), s.Profile.Storage(), s.Profile.Name, s.Members, src, preview)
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

// ConfigurationStatus identifies the verified configuration chosen for
// inspection. Only a file archive has a version sequence.
type ConfigurationStatus struct {
	Proof        *cache.CommandReceipt `json:"proof,omitempty"`
	Version      *config.Version       `json:"version,omitempty"`
	Checked      time.Time             `json:"checked"`
	CollectionID string                `json:"collection_id,omitempty"`
	Digest       evidence.Digest       `json:"digest,omitempty"`
	Source       cache.Source          `json:"source,omitempty"`
}

// DeviceStatus separates runtime coverage, configuration and refresh outcomes.
type DeviceStatus struct {
	Windows              []cache.Window       `json:"windows,omitempty"`
	ConfigurationAttempt *cache.Status        `json:"configuration_attempt,omitempty"`
	Configuration        *ConfigurationStatus `json:"configuration,omitempty"`
	ConfigurationError   failure.Code         `json:"configuration_error,omitempty"`
	ConfigurationReason  string               `json:"configuration_reason,omitempty"`
	ID                   string               `json:"device"`
	Answers              int                  `json:"answers"`
	RecordedAt           time.Time            `json:"recorded_at,omitzero"`
	Attempt              *cache.Status        `json:"attempt,omitempty"`
}

// StatusResult is the structured output of environment cache status.
type StatusResult struct {
	Environment string         `json:"environment"`
	Devices     []DeviceStatus `json:"devices"`
}

// Status reports cached command coverage and last acquisition attempts.
func (s Scope) Status(cmd *cobra.Command) error {
	ctx := cmd.Context()
	devices := s.Members.All()
	rows := make([]DeviceStatus, len(devices))
	f := snapshot.NewFleet(s.Profile.CacheDir, s.Members)
	for i, d := range devices {
		c, _, err := f.Load(ctx, d.Mgmt)
		if err != nil {
			return err
		}
		rows[i] = DeviceStatus{ID: d.ID, RecordedAt: c.RecordedAt()}
		for _, out := range c.Outputs {
			if out.OK() {
				rows[i].Answers++
			}
		}
		st, ok, err := f.Status(ctx, d.Mgmt)
		if err != nil {
			return err
		}
		if ok {
			rows[i].Attempt = cache.StatusForReport(&st)
		}
	}
	err := s.configurationStatus(ctx, devices, rows)
	if err != nil && !errors.Is(err, ErrPartial) {
		return err
	}
	now := time.Now()
	policy, _ := s.Profile.ResolveCollection("netops", 0)
	age := cache.Policy{DefaultTTL: policy.RuntimeTTL, TTL: map[evidence.Dimension]time.Duration{"configuration": policy.ConfigTTL}, Backoff: policy.RetryAfter}
	for i := range rows {
		row := &rows[i]
		var runtime, configState cache.Status
		var configAt time.Time
		if row.Attempt != nil {
			runtime = *row.Attempt
		}
		if row.ConfigurationAttempt != nil {
			configState = *row.ConfigurationAttempt
		}
		if row.Configuration != nil {
			configAt = row.Configuration.Checked
		}
		row.Windows = []cache.Window{age.Window(now, "runtime", row.RecordedAt, runtime), age.Window(now, "configuration", configAt, configState)}
	}
	if jsonOutput(cmd) {
		return errors.Join(err, cli.WriteCommandResult(cmd, StatusResult{Environment: s.Profile.Name, Devices: rows}, nil))
	}
	return errors.Join(err, renderStatus(cmd.OutOrStdout(), s.Profile.Name, rows))
}

func (s Scope) configurationStatus(ctx context.Context, devices []device.Device, rows []DeviceStatus) error {
	if s.configs == nil {
		return s.archiveStatus(ctx, devices, rows)
	}
	return s.configs.WithOfflineView(ctx, devices, func(ctx context.Context) error {
		var partial error
		for i, d := range devices {
			obs, err := s.configs.Read(ctx, d, cache.ModeOffline)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			row := &rows[i]
			row.ConfigurationAttempt = cache.StatusForReport(obs.Attempt)
			if errors.Is(err, archive.ErrNotFound) {
				continue
			}
			if err == nil && obs.Receipt.Identity == cache.IdentityUnavailable {
				err = failure.New(failure.CodeIncomplete, "configuration identity").Because("identity_unavailable")
			}
			if err != nil {
				row.ConfigurationError, row.ConfigurationReason = failure.Primary(err), failure.Reason(err)
				partial = ErrPartial
				continue
			}
			row.Configuration = &ConfigurationStatus{Proof: obs.Proof(), Version: publicVersion(obs.Version), Checked: obs.RecordedAt, Digest: obs.Digest, CollectionID: obs.BatchID, Source: obs.Receipt.Source}
		}
		return partial
	})
}

// Legacy scopes have no environment database or configuration reader.
func (s Scope) archiveStatus(ctx context.Context, devices []device.Device, rows []DeviceStatus) error {
	a, err := archive.OpenExisting(s.configRoot())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for i, d := range devices {
		head, attempt, err := a.Status(ctx, store.DeviceKey(d, d.Labels["view"]))
		if errors.Is(err, archive.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		rows[i].ConfigurationAttempt = cache.StatusForReport(attempt)
		if head != nil {
			rows[i].Configuration = &ConfigurationStatus{Proof: head.Proof, Version: publicVersion(&head.Version), Checked: head.Checked}
		}
	}
	return nil
}

// Source and Note are free-form archive annotations, not public provenance.
func publicVersion(v *config.Version) *config.Version {
	if v == nil {
		return nil
	}
	safe := *v
	safe.Source, safe.Note = "", ""
	return &safe
}

func renderStatus(w io.Writer, environment string, rows []DeviceStatus) error {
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
		if row.ConfigurationError != "" {
			configAt = string(row.ConfigurationError)
		}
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

func (s Scope) configRoot() string { return s.Profile.Storage().Configurations }
