package version

import (
	"runtime/debug"
	"testing"
)

func TestFill(t *testing.T) {
	build := func(path, version string, settings ...debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: path, Version: version}, Settings: settings}
	}
	checkout := []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.time", Value: "2026-12-24T10:00:00Z"}}
	for _, tc := range []struct {
		name string
		set  [3]string
		info *debug.BuildInfo
		want [3]string
	}{
		{"go install", [3]string{"dev", "unknown", "unknown"}, build(module, "v1.4.4"), [3]string{"1.4.4", "unknown", "unknown"}},
		{"go build in a checkout", [3]string{"dev", "unknown", "unknown"}, build(module, "v1.4.4+dirty", checkout...), [3]string{"1.4.4+dirty", "abc123", "2026-12-24T10:00:00Z"}},
		{"go run", [3]string{"dev", "unknown", "unknown"}, build(module, "(devel)"), [3]string{"dev", "unknown", "unknown"}},
		{"a release", [3]string{"1.4.4", "def456", "2026-12-25T10:00:00Z"}, build(module, "v1.4.3", checkout...), [3]string{"1.4.4", "def456", "2026-12-25T10:00:00Z"}},
		{"another program", [3]string{"dev", "unknown", "unknown"}, build("example.com/other", "v9.0.0", checkout...), [3]string{"dev", "unknown", "unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version, commit, date := fill(tc.set[0], tc.set[1], tc.set[2], tc.info)
			if got := [3]string{version, commit, date}; got != tc.want {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
