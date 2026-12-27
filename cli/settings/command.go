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

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/cli"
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
	return ResolvedCommand(env, validate, nil)
}

// ResolvedCommand lets a module use its runtime resolver for show and validate.
// The resolver must be read-only. Import always validates the source document.
func ResolvedCommand(env bootstrap.Env, validate func(context.Context, bootstrap.SettingsFile) error, resolve func(*cobra.Command, bootstrap.SettingsFile) (Locations, error)) *cobra.Command {
	group := &cobra.Command{Use: "settings", Short: "查看、校验和导入工具设置"}
	// Management commands can repair an invalid active configuration.
	group.PersistentPreRunE = func(*cobra.Command, []string) error { return nil }
	var jsonOutput, dryRun, replace bool
	show := &cobra.Command{Use: "show", Short: "显示当前设置的路径与来源", Args: cobra.NoArgs}
	group.PersistentFlags().BoolVar(&jsonOutput, "json", false, "输出 JSON")
	check := &cobra.Command{Use: "validate [FILE]", Short: "校验设置文件", Args: cobra.MaximumNArgs(1)}
	var syntaxOnly bool
	if resolve != nil {
		check.Flags().BoolVar(&syntaxOnly, "syntax-only", false, "仅校验设置文件，不解析环境和运行时覆盖项")
	}
	imp := &cobra.Command{Use: "import FILE", Short: "校验并安装当前环境的模块设置", Args: cobra.ExactArgs(1)}
	imp.Flags().BoolVar(&dryRun, "dry-run", false, "仅校验并显示目标路径")
	imp.Flags().BoolVar(&replace, "replace", false, "替换现有默认设置")
	run := func(cmd *cobra.Command, args []string) error {
		doc, locations, err := loadDocument(cmd, args, env, validate, resolve, cmd == imp || syntaxOnly)
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		switch cmd {
		case show:
			if resolve == nil {
				locations, err = describeSettings(cmd, env, doc)
				if err != nil {
					return err
				}
			}
			if jsonOutput {
				return cli.WriteCommandResult(cmd, locations, nil)
			}
			return locations.WriteText(out)
		case check:
			if jsonOutput {
				return cli.WriteCommandResult(cmd, map[string]any{"valid": true, "path": doc.Path}, nil)
			}
			_, err = fmt.Fprintln(out, "设置有效", doc.Path)
		case imp:
			dest := env.ConfigPath()
			if err := installSettings(cmd.Context(), env, doc, dest, dryRun, replace); err != nil {
				return err
			}
			if jsonOutput {
				return cli.WriteCommandResult(cmd, map[string]any{"path": doc.Path, "destination": dest, "dry_run": dryRun}, nil)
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

func describeSettings(cmd *cobra.Command, env bootstrap.Env, doc bootstrap.SettingsFile) (Locations, error) {
	var explicit string
	if cmd.Flags().Changed("environment") {
		explicit, _ = cmd.Flags().GetString("environment")
	}
	return Describe(cmd.Context(), env, doc, explicit)
}

// loadDocument validates a source file or resolves the active settings once.
// Even in the absence of a settings file the environment needs validation.
func loadDocument(cmd *cobra.Command, args []string, env bootstrap.Env, validate func(context.Context, bootstrap.SettingsFile) error, resolve func(*cobra.Command, bootstrap.SettingsFile) (Locations, error), sourceOnly bool) (bootstrap.SettingsFile, Locations, error) {
	var loc Locations
	if sourceOnly {
		resolve = nil
	}
	if resolve != nil {
		validate = func(_ context.Context, doc bootstrap.SettingsFile) error {
			var err error
			loc, err = resolve(cmd, doc)
			return err
		}
	}
	doc, err := readSettings(cmd, args, env, validate)
	if err == nil && resolve != nil && doc.Path == "" {
		loc, err = resolve(cmd, doc)
	}
	return doc, loc, err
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
	doc, err := sourceDocument(cmd, env, path, disabled, len(args) > 0)
	if err != nil {
		return bootstrap.SettingsFile{}, err
	}
	if doc.Path != "" {
		candidate := doc
		if env.Managed() && cmd.Name() == "import" {
			candidate.Path = env.ConfigPath()
		}
		if err := validate(cmd.Context(), candidate); err != nil {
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

func sourceDocument(cmd *cobra.Command, env bootstrap.Env, path string, disabled, explicit bool) (bootstrap.SettingsFile, error) {
	var doc bootstrap.SettingsFile
	var err error
	if env.Managed() && explicit && cmd.Name() == "import" {
		if disabled {
			return doc, bootstrap.ErrConfig
		}
		doc.Path = bootstrap.ResolvePath(path, ".", env.Home)
		doc.Body, _, err = bootstrap.ReadFile(cmd.Context(), doc.Path, false)
		if err == nil {
			err = bootstrap.CheckModuleSettings(doc.Body)
		}
	} else {
		doc, err = env.ReadSettings(cmd.Context(), path, disabled)
	}

	return doc, err
}

func installSettings(ctx context.Context, env bootstrap.Env, doc bootstrap.SettingsFile, dest string, dryRun, replace bool) error {
	if !env.Managed() {
		return install(doc.Path, dest, dryRun, replace)
	}
	if err := env.CheckConfigPath(dest); err != nil {
		return err
	}
	return InstallCopy(ctx, dest, doc.Body, dryRun, replace)
}
