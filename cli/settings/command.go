// Package settings provides the shared operator settings commands.
package settings

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/google/renameio/v2"
	"github.com/spf13/cobra"

	"github.com/gatework/netops/bootstrap"
	"github.com/gatework/netops/cli"
)

// Schema validates a document against an application's YAML configuration type.
func Schema[T any](body []byte) error {
	var config T
	return bootstrap.DecodeYAML(body, &config)
}

// WithSnapshotIDs checks the named fields when an operator validates or installs
// settings. An empty reference leaves the application's normal read policy active.
func WithSnapshotIDs(schema func([]byte) error, fields ...string) func([]byte) error {
	return func(body []byte) error {
		if err := schema(body); err != nil {
			return err
		}
		var values map[string]yaml.Node
		if err := yaml.Unmarshal(body, &values); err != nil {
			return fmt.Errorf("settings: %w", err)
		}
		for _, field := range fields {
			node := values[field]
			if node.Value != "" && cli.ValidateSnapshotID(node.Value) != nil {
				return &snapshotFieldError{field: field}
			}
		}
		return nil
	}
}

type snapshotFieldError struct{ field string }

func (e *snapshotFieldError) Error() string {
	return fmt.Sprintf("设置字段 %s 需要固定快照 ID，请用 cache import 导入目录", e.field)
}

// Command constructs a command group for an application's typed YAML settings.
// The schema callback receives the document bytes and must have no side effects.
func Command(env bootstrap.Env, validate func([]byte) error) *cobra.Command {
	return DocumentCommand(env, func(_ context.Context, doc bootstrap.SettingsFile) error { return validate(doc.Body) })
}

// DocumentCommand constructs settings commands whose validator also resolves local
// references relative to the selected document. Validation must be read-only.
func DocumentCommand(env bootstrap.Env, validate func(context.Context, bootstrap.SettingsFile) error) *cobra.Command {
	group := &cobra.Command{Use: "settings", Short: "查看、校验和导入工具设置"}
	// Management commands can repair an invalid active configuration.
	group.PersistentPreRunE = func(*cobra.Command, []string) error { return nil }
	var jsonOutput, dryRun, replace bool
	show := &cobra.Command{Use: "show", Short: "显示当前设置的路径与来源", Args: cobra.NoArgs}
	group.PersistentFlags().BoolVar(&jsonOutput, "json", false, "输出 JSON")
	check := &cobra.Command{Use: "validate [FILE]", Short: "校验设置文件", Args: cobra.MaximumNArgs(1)}
	imp := &cobra.Command{Use: "import FILE", Short: "将源设置文件链接为用户默认设置", Args: cobra.ExactArgs(1)}
	imp.Flags().BoolVar(&dryRun, "dry-run", false, "仅校验并显示目标路径")
	imp.Flags().BoolVar(&replace, "replace", false, "替换现有默认设置")
	run := func(cmd *cobra.Command, args []string) error {
		doc, err := readSettings(cmd, args, env, validate)
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		write := func(result any) error {
			return cli.WriteCommandResult(cmd, result, nil)
		}
		switch cmd {
		case show:
			return showSettings(cmd, env, doc, jsonOutput)
		case check:
			if jsonOutput {
				return write(map[string]any{"valid": true, "path": doc.Path})
			}
			_, err = fmt.Fprintln(out, "设置有效", doc.Path)
		case imp:
			dest := env.ConfigPath()
			if err := install(doc.Path, dest, dryRun, replace); err != nil {
				return err
			}
			if jsonOutput {
				return write(map[string]any{"path": doc.Path, "destination": dest, "dry_run": dryRun})
			}
			_, err = fmt.Fprintln(out, dest)
		}
		return err
	}
	for _, child := range []*cobra.Command{show, check, imp} {
		child.RunE = func(cmd *cobra.Command, args []string) error {
			if err := run(cmd, args); err != nil {
				return fmt.Errorf("%w: %w", bootstrap.ErrConfig, err)
			}
			return nil
		}
	}
	group.Args = cobra.NoArgs
	group.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
	group.AddCommand(show, check, imp)
	return group
}

func showSettings(cmd *cobra.Command, env bootstrap.Env, doc bootstrap.SettingsFile, jsonOutput bool) error {
	source := doc.Source
	if source == "" {
		source = "defaults"
	}
	configSource, dataSource := "default", "default"
	if env.Environ["GATEWORK_CONFIG_HOME"] != "" {
		configSource = "GATEWORK_CONFIG_HOME"
	}
	if env.Environ["GATEWORK_DATA_HOME"] != "" {
		dataSource = "GATEWORK_DATA_HOME"
	}
	if jsonOutput {
		return cli.WriteCommandResult(cmd, map[string]string{
			"path": doc.Path, "source": source,
			"config_dir": env.ConfigDir(), "config_dir_source": configSource,
			"data_root": env.DataRoot(), "data_root_source": dataSource,
		}, nil)
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n配置目录 %s (%s)\n数据根目录 %s (%s)\n",
		source, doc.Path, env.ConfigDir(), configSource, env.DataRoot(), dataSource)
	return err
}

func readSettings(cmd *cobra.Command, args []string, env bootstrap.Env, validate func(context.Context, bootstrap.SettingsFile) error) (bootstrap.SettingsFile, error) {
	path, _ := cmd.Flags().GetString("settings")
	disabled, _ := cmd.Flags().GetBool("no-settings")
	if len(args) > 0 {
		if path != "" {
			return bootstrap.SettingsFile{}, errors.New("请仅指定一个设置文件")
		}
		path = args[0]
	}
	doc, err := env.ReadSettings(cmd.Context(), path, disabled)
	if err != nil {
		return bootstrap.SettingsFile{}, err
	}
	if doc.Path != "" {
		if err := validate(cmd.Context(), doc); err != nil {
			if ctxErr := cmd.Context().Err(); ctxErr != nil {
				return bootstrap.SettingsFile{}, ctxErr
			}
			if field, ok := errors.AsType[bootstrap.FieldError](err); ok {
				return bootstrap.SettingsFile{}, fmt.Errorf("%s：%w", doc.Path, field)
			}
			// YAML type errors may quote the rejected scalar, including secrets.
			if field, ok := errors.AsType[*snapshotFieldError](err); ok {
				return bootstrap.SettingsFile{}, fmt.Errorf("%s: %w", doc.Path, field)
			}
			if problem, ok := errors.AsType[*yaml.TypeError](err); ok && len(problem.Errors) > 0 {
				line, _, _ := strings.Cut(strings.TrimPrefix(problem.Errors[0], "line "), ":")
				if n, parseErr := strconv.Atoi(line); parseErr == nil && n > 0 {
					return bootstrap.SettingsFile{}, fmt.Errorf("设置文件第 %d 行的字段或类型无效：%s", n, doc.Path)
				}
			}
			return bootstrap.SettingsFile{}, fmt.Errorf("设置文件格式或字段无效：%s", doc.Path)
		}
	}
	return doc, nil
}

func install(source, dest string, dryRun, replace bool) error {
	if dest == "" {
		return errors.New("无法确定用户设置目录")
	}
	old, oldErr := os.Stat(dest)
	current, err := os.Stat(source)
	if err != nil {
		return err
	}
	if oldErr == nil && os.SameFile(old, current) {
		return nil
	}
	if _, err := os.Lstat(dest); err == nil && !replace {
		return fmt.Errorf("设置文件已存在：%s；使用 --replace 替换", dest)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if dryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if replace {
		return renameio.Symlink(source, dest)
	}
	return os.Symlink(source, dest)
}
