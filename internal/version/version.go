// Package version reports the build version of fessup
package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
)

// Set at build time with -ldflags "-X github.com/rrchelbi/fessup/internal/version.Version=..."
var (
	Version = ""
	Commit  = ""
)

type Info struct {
	Version   string
	Commit    string
	GoVersion string
}

// Get returns the build info, falling back to module and VCS data embedded
// by the Go toolchain when ldflags were not set
func Get() Info {
	info := Info{Version: Version, Commit: Commit, GoVersion: runtime.Version()}
	if bi, ok := debug.ReadBuildInfo(); ok {
		if info.Version == "" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			info.Version = bi.Main.Version
		}
		if info.Commit == "" {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" {
					info.Commit = s.Value
				}
			}
		}
	}
	if info.Version == "" {
		info.Version = "dev"
	}
	if info.Commit == "" {
		info.Commit = "unknown"
	}
	return info
}

func (i Info) String() string {
	return fmt.Sprintf("fessup %s (commit %s, %s)", i.Version, i.Commit, i.GoVersion)
}
