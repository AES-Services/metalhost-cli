package version

import (
	"runtime/debug"
	"strings"
)

const module = "github.com/AES-Services/metalhost-cli"

// A release sets these with -ldflags.
var (
	Version = "dev"
	Commit  = "unknown"
	Date    = "unknown"
)

func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		Version, Commit, Date = fill(Version, Commit, Date, info)
	}
}

// fill takes what -ldflags did not set from what Go records in every program: `go install` gives
// the version, a build in a git checkout also the commit and its date.
func fill(version, commit, date string, info *debug.BuildInfo) (string, string, string) {
	// In another program that uses this module, the record is about that program.
	if version != "dev" || info.Main.Path != module {
		return version, commit, date
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		version = strings.TrimPrefix(v, "v")
	}
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision" && commit == "unknown":
			commit = s.Value
		case s.Key == "vcs.time" && date == "unknown":
			date = s.Value
		}
	}
	return version, commit, date
}
