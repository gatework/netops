package cli

import "runtime/debug"

// Version reports the executable's module version from Go build metadata.
func Version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}
