package cli

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/v2/term"
)

//go:embed completion.bash
var completionBash string

// SetChoices declares static options for both the catalog and shell completion.
func SetChoices(f *pflag.Flag, choices ...string) {
	if f == nil {
		return
	}
	if f.Annotations == nil {
		f.Annotations = map[string][]string{}
	}
	f.Annotations["gatework.dev/choices"] = choices
}

// DiscoveryRequest identifies process-local metadata routes before bootstrap.
func DiscoveryRequest(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "commands", "__complete", "__completeNoDesc":
		return true
	case "completion":
		return len(args) == 2 && args[1] == "bash" || slices.Contains(args[1:], "--help") || slices.Contains(args[1:], "-h")
	}
	return catalogJSONPrefix(args)
}

// Only accept the two-token equivalent of "commands --json[=BOOL]".
// An arbitrary operand named commands may belong to the application's parser.
func catalogJSONPrefix(args []string) bool {
	if len(args) != 2 || args[1] != "commands" {
		return false
	}
	if args[0] == "--json" {
		return true
	}
	value, ok := strings.CutPrefix(args[0], "--json=")
	if !ok {
		return false
	}
	_, err := strconv.ParseBool(value)
	return err == nil
}

// Discover serves an isolated metadata tree. No application callbacks, flag
// completion functions, preflight, credential providers or loggers run here.
func Discover(ctx context.Context, source *cobra.Command, args []string, out, diag io.Writer) int {
	if !DiscoveryRequest(args) {
		return term.ExitUsage
	}
	if catalogJSONPrefix(args) {
		args = []string{"commands", args[0]}
	}
	root := DiscoveryTree(source)
	root.SilenceUsage, root.SilenceErrors = true, true
	root.SetOut(out)
	root.SetErr(diag)
	root.SetArgs(args)
	commands, _, _ := root.Find([]string{"commands"})
	commands.RunE = func(c *cobra.Command, _ []string) error {
		rows := catalog(root)
		machine, _ := c.Flags().GetBool("json")
		if !machine {
			for _, r := range rows {
				if _, err := fmt.Fprintf(out, "%s\t%s\n", r.Path, r.Description); err != nil {
					return err
				}
			}
			return nil
		}
		output := term.NewCommandOutput(out)
		output.SetRequestID(term.RequestID(term.WithRequest(ctx)))
		if err := WriteResult(output, root.Name()+".commands.v1", map[string]any{"commands": rows}, nil); err != nil {
			return err
		}
		code := 0
		output.Finish(&code)
		if code != 0 {
			return io.ErrShortWrite
		}
		return nil
	}
	if args[0] == "completion" && len(args) == 2 && args[1] == "bash" {
		// Pass words directly to Cobra. This works on stock macOS Bash
		// without bash-completion, and never evaluates a user's input.
		script := strings.NewReplacer("@FUNCTION@", strings.ReplaceAll(root.Name(), "-", "_"), "@BINARY@", root.Name()).Replace(completionBash)
		if _, err := io.WriteString(out, script); err != nil {
			return term.ExitError
		}
		return 0
	}
	if args[0] == "commands" || args[0] == "completion" {
		if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
			output := term.NewCommandOutput(out)
			root.SetOut(output)
			_, err := Execute(term.WithRequest(ctx), root)
			if err != nil {
				return term.ExitUsage
			}
			code := 0
			output.Finish(&code)
			return code
		}
	}
	if _, err := Execute(ctx, root); err != nil {
		_, _ = fmt.Fprintln(diag, "请检查命令参数，使用 commands --json 查看用法")
		return term.ExitUsage
	}
	return 0
}

func hasChild(c *cobra.Command, name string) bool {
	for _, child := range c.Commands() {
		if child.Name() == name {
			return true
		}
	}
	return false
}

const helpGroup = "gatework.dev/help-group"

func executable(c *cobra.Command) bool {
	return c.Annotations["gatework.dev/dispatch"] == "true" || !c.HasSubCommands() || c.Runnable() && c.Annotations[helpGroup] != "true"
}

func metadataOnly(*cobra.Command, []string) error { return ErrUsage }

// DiscoveryTree captures each command's effective flags before a dispatcher
// mounts an independent CLI. Its options must come only from its own parser.
// The returned tree is strictly for discovery, never for execution.
func DiscoveryTree(source *cobra.Command) *cobra.Command {
	root := metadataTree(source)
	if !hasChild(root, "completion") {
		root.AddCommand(&cobra.Command{Use: "completion [bash]", Short: "生成 Bash 补全脚本", ValidArgs: []string{"bash"}, RunE: metadataOnly})
	}
	completion, _, _ := root.Find([]string{"completion"})
	if completion.Flag("json") == nil {
		completion.Flags().Bool("json", false, "以 JSON 显示帮助")
	}
	if !hasChild(root, "commands") {
		commands := &cobra.Command{Use: "commands", Short: "列出命令、参数和作用范围", Args: cobra.NoArgs, RunE: metadataOnly}
		commands.Flags().Bool("json", false, "输出机器可读的命令目录")
		commands.InitDefaultHelpFlag()
		commands.Flags().Lookup("help").Usage = "查看帮助"
		root.AddCommand(commands)
	}
	return root
}

// Copy flags individually: Cobra keys its dynamic completion functions by
// flag pointer. In particular, never reuse inventory-backed callbacks.
func metadataTree(src *cobra.Command) *cobra.Command {
	dst := &cobra.Command{Use: src.Use, Short: src.Short, Long: src.Long, Example: src.Example, Aliases: src.Aliases, ValidArgs: src.ValidArgs, Annotations: src.Annotations}
	if src.GroupID != "" && src.Parent() != nil {
		for _, section := range src.Parent().Groups() {
			if section.ID == src.GroupID {
				dst.Annotations = maps.Clone(src.Annotations)
				if dst.Annotations == nil {
					dst.Annotations = make(map[string]string)
				}
				dst.Annotations["gatework.dev/section"] = strings.TrimSuffix(section.Title, "：")
				break
			}
		}
	}
	if executable(src) {
		dst.RunE = metadataOnly
	}
	for _, set := range []*pflag.FlagSet{src.LocalFlags(), visibleInheritedFlags(src)} {
		set.VisitAll(func(f *pflag.Flag) {
			if f.Hidden || f.Deprecated != "" {
				return
			}
			clone := *f
			dst.Flags().AddFlag(&clone)
			values := choices(src, f)
			if len(values) > 0 {
				_ = dst.RegisterFlagCompletionFunc(f.Name, staticOptions(values))
			}
		})
	}
	for _, c := range src.Commands() {
		if !c.Hidden && c.Deprecated == "" && c.Name() != "help" {
			dst.AddCommand(metadataTree(c))
		}
	}
	return dst
}

func staticOptions(options []string) cobra.CompletionFunc {
	return func(_ *cobra.Command, _ []string, prefix string) ([]cobra.Completion, cobra.ShellCompDirective) {
		var matches []string
		for _, s := range options {
			if strings.HasPrefix(s, prefix) {
				matches = append(matches, s)
			}
		}
		return matches, cobra.ShellCompDirectiveNoFileComp
	}
}

func choices(c *cobra.Command, f *pflag.Flag) []string {
	if v := f.Annotations["gatework.dev/choices"]; len(v) > 0 {
		return v
	}
	switch f.Name {
	case "kind":
		if c.Name() == "collect" || c.Name() == "watch" {
			return []string{"running-config", "runtime", "both"}
		}
	case "format":
		if c.Root().Name() == "net-mcp" && (strings.Contains(c.CommandPath(), " audit ") || strings.Contains(c.CommandPath(), " change ") || strings.Contains(c.CommandPath(), " token ")) {
			return []string{"json"}
		}
		return []string{"text", "json"}
	case "baseline-catalog":
		return []string{"baseline-ai", "full"}
	case "catalog":
		if c.Name() == "net-mcp" {
			return []string{"default", "baseline-ai", "full", "compact", "firemon-ai", "netdisco", "zabbix", "assurance"}
		}
	}
	return nil
}

// FlagContract records constraints enforced by a command's own validator.
// It is descriptive only and cannot authorize an operation.
type FlagContract struct {
	OneRequired []string
	Required    bool
	Requires    []string
	Exclusive   []string
	Effect      string
}

// SetFlagContract attaches extra metadata without replacing Cobra annotations.
func SetFlagContract(f *pflag.Flag, rule FlagContract) {
	if f.Annotations == nil {
		f.Annotations = make(map[string][]string)
	}
	if rule.Required {
		f.Annotations["gatework.dev/required"] = []string{"true"}
	}
	f.Annotations["gatework.dev/one-required"] = slices.Clone(rule.OneRequired)
	f.Annotations["gatework.dev/requires"] = slices.Clone(rule.Requires)
	f.Annotations["gatework.dev/exclusive"] = slices.Clone(rule.Exclusive)
	if rule.Effect != "" {
		f.Annotations["gatework.dev/effect"] = []string{rule.Effect}
	}
}

// DescribeChangeActions publishes a reviewed change command's existing
// validation rules. The extra flags must be exclusive to the indicated action.
// Keep validation in the command so discovery cannot affect authorization,
// error messages or the exit code for a missing action.
func DescribeChangeActions(cmd *cobra.Command, plan, apply []string) {
	actions := []string{"plan", "show", "apply", "verify"}
	describe := func(name, effect string, required []string) {
		SetFlagContract(cmd.Flags().Lookup(name), FlagContract{OneRequired: actions, Effect: effect, Requires: required})
		for _, flag := range required {
			SetFlagContract(cmd.Flags().Lookup(flag), FlagContract{Requires: []string{name}})
		}
	}
	describe("plan", "plan", plan)
	describe("show", "read", nil)
	describe("apply", "operator", apply)
	describe("verify", "verify", nil)
}

type commandInfo struct {
	Section       string     `json:"section,omitempty"`
	Details       string     `json:"details,omitempty"`
	Runnable      bool       `json:"runnable"`
	Aliases       []string   `json:"aliases,omitempty"`
	Path          string     `json:"path"`
	Usage         string     `json:"usage"`
	Description   string     `json:"description"`
	Example       string     `json:"example,omitempty"`
	Effect        string     `json:"effect"`
	Configuration string     `json:"configuration"`
	Flags         []flagInfo `json:"flags"`
}
type flagInfo struct {
	OneRequired []string `json:"one_required,omitempty"`
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Default     string   `json:"default,omitempty"`
	Choices     []string `json:"enum,omitempty"`
	Exclusive   []string `json:"exclusive,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Requires    []string `json:"requires,omitempty"`
	Effect      string   `json:"effect,omitempty"`
}

func optionEffect(c *cobra.Command, f *pflag.Flag) string {
	if effect := f.Annotations["gatework.dev/effect"]; len(effect) > 0 {
		return effect[0]
	}
	switch f.Name {
	case "apply", "deploy", "execute", "commit", "submit", "approve", "import":
		return "operator"
	case "plan":
		if c.Name() == "change" {
			return "plan"
		}
	case "live", "collect":
		if f.Value.Type() == "bool" {
			return "collect"
		}
	}

	return ""
}

func optionGroup(f *pflag.Flag, annotation string, result []string, includeSelf bool) []string {
	for _, group := range f.Annotations[annotation] {
		for name := range strings.FieldsSeq(group) {
			if (includeSelf || name != f.Name) && !slices.Contains(result, name) {
				result = append(result, name)
			}
		}
	}
	return result
}

func describeOption(c *cobra.Command, f *pflag.Flag) flagInfo {
	v := flagInfo{Name: f.Name, Type: f.Value.Type(), Description: f.Usage, Default: f.DefValue, Choices: choices(c, f), Required: len(f.Annotations[cobra.BashCompOneRequiredFlag]) != 0}
	v.Required = v.Required || len(f.Annotations["gatework.dev/required"]) > 0
	v.Requires = optionGroup(f, "cobra_annotation_required_if_others_set", slices.Clone(f.Annotations["gatework.dev/requires"]), false)
	v.Exclusive = optionGroup(f, "cobra_annotation_mutually_exclusive", slices.Clone(f.Annotations["gatework.dev/exclusive"]), false)
	v.OneRequired = optionGroup(f, "cobra_annotation_one_required", slices.Clone(f.Annotations["gatework.dev/one-required"]), true)
	if excluded := inheritedExclusions(c); len(excluded) != 0 {
		unavailable := func(name string) bool {
			return slices.Contains(excluded, name) && c.LocalFlags().Lookup(name) == nil
		}
		v.Requires = slices.DeleteFunc(v.Requires, unavailable)
		v.Exclusive = slices.DeleteFunc(v.Exclusive, unavailable)
		v.OneRequired = slices.DeleteFunc(v.OneRequired, unavailable)
	}
	v.Effect = optionEffect(c, f)
	if c.Name() == "collect" || c.Name() == "watch" {
		group := []string{"kind", "dimension"}
		if f.Name == "all" || f.Name == "select" {
			group = []string{"all", "select"}
		} else if f.Name != "kind" && f.Name != "dimension" {
			group = nil
		}
		for _, other := range group {
			if other != f.Name && c.Flag(other) != nil && !slices.Contains(v.Exclusive, other) {
				v.Exclusive = append(v.Exclusive, other)
			}
		}
	}
	for _, s := range []string{"password", "secret", "credential", "token", "socket", "config", "key", "auth", "env-file"} {
		if f.Name != "config-versions" && strings.Contains(f.Name, s) {
			v.Default = ""
			break
		}
	}
	return v
}

func catalog(root *cobra.Command) []commandInfo {
	var rows []commandInfo
	var visit func(*cobra.Command)
	visit = func(c *cobra.Command) {
		effect, setting := commandScope(c)
		row := commandInfo{Section: c.Annotations["gatework.dev/section"], Details: c.Long, Runnable: executable(c), Aliases: c.Aliases, Path: c.CommandPath(), Usage: helpUseLine(c), Description: c.Short, Example: helpExample(c), Effect: effect, Configuration: setting, Flags: []flagInfo{}}
		for _, set := range []*pflag.FlagSet{c.LocalFlags(), visibleInheritedFlags(c)} {
			set.VisitAll(func(f *pflag.Flag) {
				if !f.Hidden && f.Deprecated == "" {
					row.Flags = append(row.Flags, describeOption(c, f))
				}
			})
		}
		rows = append(rows, row)
		for _, child := range c.Commands() {
			if !child.Hidden && child.Name() != "help" {
				visit(child)
			}
		}
	}
	visit(root)
	return rows
}

const (
	commandEffectKey = "gatework.dev/command-effect"
	commandConfigKey = "gatework.dev/command-configuration"
)

// SetCommandScope describes an operation independently of its mounted CLI path.
// These annotations are used only for discovery, never for authorization.
func SetCommandScope(c *cobra.Command, effect, configuration string) {
	if c.Annotations == nil {
		c.Annotations = make(map[string]string)
	}
	c.Annotations[commandEffectKey] = effect
	c.Annotations[commandConfigKey] = configuration
}

// Never grant permissions from CLI metadata. Unknown native operations
// require operator review; the operation registry remains authoritative.
func commandScope(c *cobra.Command) (string, string) {
	if !executable(c) {
		return "group", "command"
	}
	if effect, config := c.Annotations[commandEffectKey], c.Annotations[commandConfigKey]; effect != "" && config != "" {
		return effect, config
	}
	path := c.CommandPath()
	if effect, setting := nativeScope(c, path); effect != "" {
		return effect, setting
	}
	return commonScope(c, path)
}

func nativeScope(c *cobra.Command, path string) (string, string) {
	// Native MCP operations use the local control socket or a provider,
	// even when a verb also exists under an environment-backed command.
	if c.Root().Name() == "net-mcp" {
		switch {
		case strings.HasPrefix(path, "net-mcp token "), strings.HasPrefix(path, "net-mcp change "), path == "net-mcp audit export":
			return "operator", "control_socket"
		case strings.HasPrefix(path, "net-mcp audit "):
			return "query", "control_socket"
		case strings.HasPrefix(path, "net-mcp query ") && c.Name() == "refresh":
			return "collect", "provider"
		}
	}
	switch path {
	case "netops schedule run", "netops schedule sample run":
		return "collect", "environment"
	case "netops schedule status", "netops schedule sample plan", "netops schedule sample status":
		return "offline_read", "environment"
	case "net-mcp":
		return "service", "policy"
	}
	if c.Root().Name() == "tftp-archive" && c == c.Root() {
		return "archive", "--root"
	}
	return "", ""
}

func commonScope(c *cobra.Command, path string) (string, string) {
	// Mixed-mode commands must never be advertised as a read simply
	// because they also accept a query or collection flag.
	for _, flag := range []string{"apply", "deploy", "execute", "commit", "submit", "approve", "import"} {
		if c.Flag(flag) != nil {
			return "operator", "environment"
		}
	}
	switch c.Name() {
	case "commands", "completion", "describe", "version":
		return "metadata", "none"
	case "collect", "refresh", "watch":
		return "collect", "environment"
	case "plan", "preview", "retry-preview":
		return "plan", "environment"
	case "apply", "deploy", "approve", "commit", "rollback", "execute", "delete", "remove", "add", "create", "update", "revoke", "rotate", "submit", "retry-submit", "cancel", "remote", "tftp":
		return "operator", "environment"
	case "prune", "compact", "import", "export", "rebuild", "migrate", "restore", "save", "index", "maintain", "backfill", "activate", "register", "retry-cancel", "sync", "build":
		return "operator", "environment"
	case "serve":
		return "service", "policy"
	}
	switch {
	case strings.HasSuffix(path, " settings init"):
		return "local_write", "none"
	case strings.HasSuffix(path, " settings defaults"), strings.HasSuffix(path, " settings paths"), strings.HasSuffix(path, " settings doctor"):
		return "metadata", "none"
	case strings.HasSuffix(path, " settings show"), strings.HasSuffix(path, " settings diff"), strings.HasSuffix(path, " settings explain"), strings.HasSuffix(path, " settings validate"), strings.HasSuffix(path, " cache status"), strings.HasSuffix(path, " history verify"), strings.HasSuffix(path, " history holds"):
		return "offline_read", "environment"
	case strings.HasSuffix(path, " suite status"):
		return "metadata", "none"
	case strings.HasSuffix(path, " history versions"), strings.HasSuffix(path, " history status"):
		return "offline_read", "environment"
	case strings.Contains(path, " history "):
		return "operator", "environment"
	case c.LocalNonPersistentFlags().Lookup("collect") != nil || c.LocalNonPersistentFlags().Lookup("live") != nil:
		return "offline_or_authorized_refresh", "environment"
	case strings.HasPrefix(path, "net-mcp query "), c.Root().Name() == "netdisco", c.Root().Name() == "zabbix":
		return "query", "provider"
	case path == "netops locate", path == "netops check", path == "netops path", path == "netops diagnose":
		return "offline_or_authorized_refresh", "environment"
	case path == "netops evidence":
		return "offline_or_authorized_refresh", "environment"
	case strings.Contains(path, " evidence "), strings.Contains(path, " snapshot "), strings.Contains(path, " jobs "), strings.Contains(path, " ledger "), strings.HasSuffix(path, " trend"), strings.HasSuffix(path, " risk history"), strings.HasSuffix(path, " retry-status"):
		return "offline_read", "environment"
	case strings.HasPrefix(path, "wireless inspect "), strings.HasPrefix(path, "netops wireless inspect "):
		return "offline_or_authorized_refresh", "environment"
	case strings.HasPrefix(path, "bam ") || strings.HasPrefix(path, "netops bam "):
		if c.Name() == "list" || c.Name() == "get" || c.Name() == "lookup" {
			return "query", "provider"
		}
	}
	return "operator_review", "command"
}
