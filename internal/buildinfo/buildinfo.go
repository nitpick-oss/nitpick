// Package buildinfo says which build a binary is. The release workflow sets
// Version and Commit with -ldflags; a build that did not has them as "dev" and
// "unknown", and says so, rather than guessing from the environment.
package buildinfo

import (
	"runtime"
	"runtime/debug"
)

// Set by -ldflags "-X github.com/nitpick-oss/nitpick/internal/buildinfo.Version=...".
var (
	Version = "dev"
	Commit  = "unknown"
)

// Info is what a running binary can say about itself.
type Info struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
	// Stamped is false when the linker was not given a version, so a "dev" server
	// is told apart from one that was released as 0.0.0.
	Stamped bool `json:"stamped"`
}

// Read returns the build's information. A commit the linker did not set is taken
// from the VCS stamp Go embeds, when there is one.
func Read() Info {
	commit := Commit
	if commit == "unknown" {
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" && s.Value != "" {
					commit = s.Value
				}
			}
		}
	}
	return Info{
		Version:   Version,
		Commit:    commit,
		GoVersion: runtime.Version(),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
		Stamped:   Version != "dev",
	}
}
