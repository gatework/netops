package cli

import (
	"runtime/debug"

	"github.com/spf13/cobra"

	"github.com/gatework/netops/v2/term"
)

// releaseVersion is set by source-archive builds with
// -ldflags "-X github.com/gatework/netops/v2/cli.releaseVersion=<tag>".
var releaseVersion string

// Version reports the executable's module version from Go build metadata.
func Version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	if releaseVersion != "" {
		return releaseVersion
	}
	return "(devel)"
}

// Cobra ordinarily returns text before format flags or error handling run.
// Run the local flag through normal validation and the shared result writer.
func configureVersion(root *cobra.Command) {
	version := root.Version
	if version == "" {
		return
	}
	root.Version = ""
	run := root.RunE
	root.RunE = func(cmd *cobra.Command, args []string) error {
		enabled, _ := cmd.Flags().GetBool("version")
		if !enabled {
			if run != nil {
				return run(cmd, args)
			}
			if cmd.Run != nil {
				cmd.Run(cmd, args)
				return nil
			}
			return cmd.Help()
		}
		SetResultSchema(cmd, cmd.Name()+".version.v1")
		if machine, _ := cmd.Flags().GetBool("json"); machine {
			return WriteCommandResult(cmd, map[string]string{"version": version}, nil)
		}
		return term.Printf(cmd.OutOrStdout(), "%s %s\n", cmd.Name(), version)
	}
}
