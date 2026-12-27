package cli

import "runtime/debug"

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
