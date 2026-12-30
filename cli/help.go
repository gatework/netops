package cli

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"text/template"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/gatework/netops/v2/term"
)

// ProjectURL is shared by human help and machine-readable help.
const ProjectURL = "https://github.com/gatework"

const usageTemplate = `用法：{{if and .HasAvailableSubCommands (eq .Use .Name) (not (executable .))}}
  {{helpPath .}} [命令]{{else}}{{if .Runnable}}
  {{useLine .}}{{end}}{{if .HasAvailableSubCommands}}
  {{helpPath .}} <子命令>{{end}}{{end}}{{if gt (len .Aliases) 0}}

别名：
  {{.NameAndAliases}}{{end}}{{if .HasExample}}

示例：
{{helpExample .}}{{end}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

子命令：{{range $cmds}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{.Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{if not .AllChildCommandsHaveGroup}}

其他：{{range $cmds}}{{if (and (eq .GroupID "") .IsAvailableCommand)}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

操作选项：
{{cleanFlags .LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{$inherited := inheritedFlags .}}{{if $inherited.HasAvailableFlags}}

全局参数：
{{cleanFlags $inherited.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableSubCommands}}

运行 "{{helpPath .}} <子命令> --help" 查看子命令用法。{{end}}

命令目录  {{helpPath .Root}} commands --json
项目主页  ` + ProjectURL + `
`

var (
	// flagType matches pflag's value placeholder after a flag name.
	flagType = regexp.MustCompile(`^(\s*(?:-\w, )?--[\w-]+) (stringArray|strings|string|int|float64|float|duration)( +)`)
	// flagDefault matches pflag's default suffix.
	flagDefault = regexp.MustCompile(` \(default (.*)\)$`)
	typeNames   = map[string]string{
		"stringArray": "列表", "strings": "列表", "string": "文本", "int": "整数", "float": "小数", "float64": "小数", "duration": "时长",
	}
)

// cleanFlags translates pflag's usage lines: value placeholders and
// "(default X)" become Chinese, and "[=true|false]" on boolean flags is
// blanked. Placeholders are padded to their English width (CJK runes are
// two columns wide) so descriptions stay aligned.
func cleanFlags(s string) string {
	const marker = "[=true|false]"
	lines := strings.Split(strings.ReplaceAll(s, marker, strings.Repeat(" ", len(marker))), "\n")
	for i, l := range lines {
		l = flagType.ReplaceAllStringFunc(l, func(m string) string {
			g := flagType.FindStringSubmatch(m)
			name := typeNames[g[2]]
			pad := len(g[2]) + len(g[3]) - 2*utf8.RuneCountInString(name)
			return g[1] + " " + name + strings.Repeat(" ", max(pad, 1))
		})
		lines[i] = flagDefault.ReplaceAllString(l, "（默认 $1）")
	}
	return strings.Join(lines, "\n")
}

var usage = template.Must(template.New("usage").Funcs(template.FuncMap{
	"executable":              executable,
	"inheritedFlags":          visibleInheritedFlags,
	"helpPath":                helpPath,
	"helpExample":             helpExample,
	"cleanFlags":              cleanFlags,
	"useLine":                 func(c *cobra.Command) string { return strings.ReplaceAll(helpUseLine(c), "[flags]", "[参数]") },
	"trimTrailingWhitespaces": func(s string) string { return strings.TrimRight(s, " \t\r\n") },
	"rpad":                    func(s string, width int) string { return fmt.Sprintf("%-*s", width, s) },
}).Parse(usageTemplate))

func machineHelp(cmd *cobra.Command) bool {
	if flag := cmd.Flag("json"); flag != nil && flag.Value.String() == "true" {
		return true
	}
	flag := cmd.Flag("format")
	return flag != nil && flag.Changed && flag.Value.String() == "json"
}

type helpSection struct {
	Title    string   `json:"title"`
	Commands []string `json:"commands"`
}

func helpSections(cmd *cobra.Command) []helpSection {
	result := []helpSection{}
	for _, g := range cmd.Groups() {
		s := helpSection{Title: strings.TrimSuffix(g.Title, "：")}
		for _, c := range cmd.Commands() {
			if c.GroupID == g.ID && c.IsAvailableCommand() {
				s.Commands = append(s.Commands, c.Name())
			}
		}
		if len(s.Commands) > 0 {
			result = append(result, s)
		}
	}
	return result
}

func writeHelp(out io.Writer, cmd *cobra.Command) error {
	return WriteResult(out, cmd.Root().Name()+".help.v1", HelpResult(cmd), nil)
}

// HelpResult describes the same topic for callers with their own output envelope.
func HelpResult(cmd *cobra.Command) map[string]any {
	initHelpFlag(cmd)
	children := []string{}
	for _, c := range cmd.Commands() {
		if c.IsAvailableCommand() {
			children = append(children, c.Name())
		}
	}
	type option struct {
		Name  string `json:"name"`
		Type  string `json:"type"`
		Usage string `json:"usage"`
	}
	options := []option{}
	for _, set := range []*pflag.FlagSet{cmd.LocalFlags(), visibleInheritedFlags(cmd)} {
		set.VisitAll(func(f *pflag.Flag) {
			if !f.Hidden && f.Deprecated == "" {
				options = append(options, option{f.Name, f.Value.Type(), f.Usage})
			}
		})
	}
	return map[string]any{
		"project_url": ProjectURL, "sections": helpSections(cmd),
		"command": cmd.CommandPath(), "usage": helpUseLine(cmd), "description": helpDescription(cmd),
		"commands": children, "flags": options, "example": helpExample(cmd),
	}
}

func initHelpFlag(cmd *cobra.Command) {
	cmd.InitDefaultHelpFlag()
	if flag := cmd.Flags().Lookup("help"); flag != nil {
		flag.Usage = "查看帮助"
	}
}

// PrintHelp renders a static topic also used by native flag dispatchers.
func PrintHelp(out io.Writer, cmd *cobra.Command) error {
	initHelpFlag(cmd)
	if desc := helpDescription(cmd); desc != "" {
		if _, err := fmt.Fprintln(out, desc+"\n"); err != nil {
			return err
		}
	}
	return usage.Execute(out, cmd)
}

const helpProgram = "gatework.dev/help-program"

// SetHelpProgram sets the executable and optional suite prefix for copyable
// help text. Native command paths, result schemas and settings stay unchanged.
func SetHelpProgram(root *cobra.Command, argv ...string) {
	if root.Annotations == nil {
		root.Annotations = make(map[string]string)
	}
	root.Annotations[helpProgram] = term.ShellCommand(argv)
}

func helpLine(cmd *cobra.Command, line string) string {
	root := cmd.Root()
	program := root.Annotations[helpProgram]
	if program == "" {
		launcher := root.Annotations["gatework.dev/launcher"]
		if launcher == "" {
			return line
		}
		program = launcher + " " + root.Name()
	}
	return program + strings.TrimPrefix(line, root.DisplayName())
}

func helpPath(cmd *cobra.Command) string {
	return helpLine(cmd, cmd.CommandPath())
}

func helpUseLine(cmd *cobra.Command) string {
	return helpLine(cmd, cmd.UseLine())
}

func helpExample(cmd *cobra.Command) string {
	// A suite may also mount the domain's metadata below its own root.
	domain := cmd
	for domain.HasParent() && domain.Annotations[helpProgram] == "" {
		domain = domain.Parent()
	}
	path := helpPath(domain)
	if path == domain.Name() {
		return cmd.Example
	}
	lines := strings.Split(cmd.Example, "\n")
	for i, line := range lines {
		body := strings.TrimLeft(line, " \t")
		if body == domain.Name() || strings.HasPrefix(body, domain.Name()+" ") {
			lines[i] = line[:len(line)-len(body)] + path + strings.TrimPrefix(body, domain.Name())
		}
	}
	return strings.Join(lines, "\n")
}

func helpDescription(cmd *cobra.Command) string {
	if description := strings.TrimSpace(cmd.Long); description != "" {
		return description
	}
	return cmd.Short
}

// WriteMachineHelp writes structured help when requested by a JSON flag.
// A false return lets the caller use its normal human-readable help.
func WriteMachineHelp(cmd *cobra.Command) (bool, error) {
	if !machineHelp(cmd) {
		return false, nil
	}
	SetResultSchema(cmd, cmd.Root().Name()+".help.v1")
	return true, writeHelp(cmd.OutOrStdout(), cmd)
}

// ShowHelp displays the requested topic and reports an unrecognized command path.
func ShowHelp(cmd *cobra.Command, args []string) error {
	target, remaining, err := cmd.Root().Find(args)
	if err != nil || len(remaining) > 0 {
		return fmt.Errorf("%w: 未知帮助主题 %q", ErrUsage, strings.Join(args, " "))
	}
	if machineHelp(cmd) {
		SetResultSchema(cmd, cmd.Root().Name()+".help.v1")
		return writeHelp(cmd.OutOrStdout(), target)
	}
	return target.Help()
}

func configureHelp(root *cobra.Command) {
	root.SetUsageFunc(func(cmd *cobra.Command) error { return usage.Execute(cmd.OutOrStderr(), cmd) })
	root.SetVersionTemplate("{{.Name}} {{.Version}}\n")
	if root.Flags().Lookup("version") == nil {
		root.Flags().Bool("version", false, "显示版本")
	}
	skipSettings := func(*cobra.Command, []string) error { return nil }
	toolsGroup := ""
	if root.ContainsGroup("other") {
		toolsGroup = "other"
	}
	root.SetHelpCommand(&cobra.Command{GroupID: toolsGroup, PersistentPreRunE: skipSettings, Use: "help [子命令]", Short: "查看命令帮助", RunE: ShowHelp})
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(&cobra.Command{
		PersistentPreRunE: skipSettings,
		GroupID:           toolsGroup,
		Use:               "completion [bash|zsh|fish|powershell]",
		Short:             "生成 shell 自动补全脚本",
		Args:              cobra.ExactArgs(1),
		ValidArgs:         []string{"bash", "zsh", "fish", "powershell"},
		RunE: func(c *cobra.Command, args []string) error {
			out := c.OutOrStdout()
			switch args[0] {
			case "bash":
				return c.Root().GenBashCompletionV2(out, true)
			case "zsh":
				return c.Root().GenZshCompletion(out)
			case "fish":
				return c.Root().GenFishCompletion(out, true)
			case "powershell":
				return c.Root().GenPowerShellCompletionWithDesc(out)
			default:
				return fmt.Errorf("%w: 不支持的 shell %q", ErrUsage, args[0])
			}
		},
	})
}
