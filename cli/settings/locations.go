package settings

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/term"
)

// Locations contains the public paths and their sources for settings show.
// An empty environment means standalone mode. Its tool directory still has a
// default namespace, while shared cache and snapshots require a selected profile.
type Locations struct {
	Database           string `json:"database"`
	Path               string `json:"path"`
	Source             string `json:"source"`
	ConfigDir          string `json:"config_dir"`
	ConfigDirSource    string `json:"config_dir_source"`
	DataRoot           string `json:"data_root"`
	DataRootSource     string `json:"data_root_source"`
	Environment        string `json:"environment"`
	EnvironmentSource  string `json:"environment_source"`
	EnvironmentPath    string `json:"environment_path"`
	Inventory          string `json:"inventory"`
	InventorySource    string `json:"inventory_source"`
	ToolDir            string `json:"tool_dir"`
	ToolDirSource      string `json:"tool_dir_source"`
	CacheDir           string `json:"cache_dir"`
	CacheDirSource     string `json:"cache_dir_source"`
	SnapshotsDir       string `json:"snapshots_dir"`
	SnapshotsDirSource string `json:"snapshots_dir_source"`
}

// Describe resolves locations from the selected settings document and optional
// --environment. It only reads the environment profile, never the inventory,
// credentials or data directories.
func Describe(ctx context.Context, env bootstrap.Env, doc bootstrap.SettingsFile, explicitEnvironment string) (Locations, error) {
	if err := ctx.Err(); err != nil {
		return Locations{}, err
	}
	var refs struct {
		Environment string `yaml:"environment"`
		Inventory   string `yaml:"inventory"`
	}
	if err := yaml.Unmarshal(doc.Body, &refs); err != nil {
		return Locations{}, fmt.Errorf("%w: 设置文件中的环境或清单引用无效", bootstrap.ErrConfig)
	}
	profile, err := env.ReadEnvironmentFrom(ctx, explicitEnvironment, refs.Environment, doc)
	if err != nil {
		return Locations{}, err
	}
	inventory := bootstrap.ResolvePath(refs.Inventory, filepath.Dir(doc.Path), env.Home)
	return DescribeResolved(env, doc, profile, inventory), nil
}

// DescribeResolved describes the same locations without I/O for a caller that
// already ran Env.ReadEnvironment and resolved its standalone inventory path.
func DescribeResolved(env bootstrap.Env, doc bootstrap.SettingsFile, profile *bootstrap.Environment, inventory string) Locations {
	l := Locations{
		Path: doc.Path, Source: cmp.Or(doc.Source, "defaults"),
		ConfigDir: env.ConfigDir(), DataRoot: env.DataRoot(),
		EnvironmentSource: "none", Inventory: inventory, InventorySource: "none",
		ToolDir: env.ToolDir("default"), ToolDirSource: "default",
		CacheDirSource: "none", SnapshotsDirSource: "none",
	}
	l.ConfigDirSource = rootSource(env, "GATEWORK_CONFIG_HOME", l.ConfigDir)
	l.DataRootSource = rootSource(env, "GATEWORK_DATA_HOME", l.DataRoot)
	if l.ToolDir == "" {
		l.ToolDirSource = "unavailable"
	}
	if inventory != "" {
		l.InventorySource = "settings"
	}
	if profile != nil {
		l.Environment, l.EnvironmentSource, l.EnvironmentPath = profile.Name, profile.NameSource, profile.Path
		l.Inventory, l.InventorySource = profile.Inventory, "environment"
		if l.Inventory == "" {
			l.InventorySource = "none"
		}
		l.ToolDir, l.ToolDirSource = env.ToolDir(profile.Name), "environment"
		l.CacheDir, l.CacheDirSource = profile.CacheDir, "environment"
		l.SnapshotsDir, l.SnapshotsDirSource = profile.Storage().Snapshots, "environment"
	}
	if env.Managed() {
		if l.Environment == "" {
			l.Environment, l.EnvironmentSource = env.EnvironmentName(nil), "default"
			if env.Environ["GATEWORK_ENVIRONMENT"] != "" {
				l.EnvironmentSource = "GATEWORK_ENVIRONMENT"
			}
		}
		m := env.Paths(l.Environment)
		l.DataRootSource = "GATEWORK_HOME"
		l.ConfigDirSource = "layout"
		l.Database = m.Database()
		l.CacheDir, l.CacheDirSource = m.Cache(), "layout"
		if profile != nil {
			l.CacheDir, l.CacheDirSource = m.SharedCache(), "environment"
		}
		l.SnapshotsDir, l.SnapshotsDirSource = m.SharedSnapshots(), "layout"
		// There is no module-wide directory in a purpose-first layout.
		// Retain tool_dir for clients that used it as the batch root.
		switch env.App {
		case "netops", "baseline", "fabric", "swtele", "firemon":
			l.ToolDir, l.ToolDirSource = m.Collections(), "layout"
		default:
			l.ToolDir, l.ToolDirSource = "", "unavailable"
		}
	} else if l.DataRoot != "" {
		l.Database = filepath.Join(l.DataRoot, cmp.Or(l.Environment, "default")+".sqlite")
	}
	return l
}

func rootSource(env bootstrap.Env, key, path string) string {
	switch {
	case env.Environ[key] != "":
		return key
	case path == "":
		return "unavailable"
	default:
		return "default"
	}
}

// WriteText writes the locations as YAML comments so tools can append their
// effective settings to the same output. Each path occupies one terminal line.
func (l Locations) WriteText(w io.Writer) error {
	for _, row := range [...]struct{ label, value, source string }{
		{"环境数据库", l.Database, l.DataRootSource},
		{"设置文件", l.Path, l.Source},
		{"配置目录", l.ConfigDir, l.ConfigDirSource},
		{"数据根目录", l.DataRoot, l.DataRootSource},
		{"环境", l.Environment, l.EnvironmentSource},
		{"环境文件", l.EnvironmentPath, l.EnvironmentSource},
		{"设备清单", l.Inventory, l.InventorySource},
		{"工具目录", l.ToolDir, l.ToolDirSource},
		{"缓存目录", l.CacheDir, l.CacheDirSource},
		{"快照目录", l.SnapshotsDir, l.SnapshotsDirSource},
	} {
		if err := term.Printf(w, "# %s %s (%s)\n", row.label, term.SingleLine(cmp.Or(row.value, "—")), row.source); err != nil {
			return err
		}
	}
	return nil
}
