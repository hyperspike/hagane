// Package version says what a build is: its release, its commit, and the
// oldest release it upgrades from (docs/design/maintenance-and-upgrades.md,
// part 2). The schemas it was built for are the store's to say
// (store.Latest).
package version

import (
	"runtime/debug"
	"strings"
)

// Release is set at build time:
//
//	-ldflags "-X github.com/hyperspike/hagane/internal/version.Release=0.42.0"
//
// A build without it is a development build, "dev".
var Release = "dev"

// UpgradesFrom is the oldest release a cell may run while this one is
// rolled out: upgrades go one release at a time. Empty in a development
// build, which upgrades from anything. Set with Release.
var UpgradesFrom = ""

// Revision is the commit the binary was built from, with "+dirty" when the
// tree had changes; empty when the build recorded none.
func Revision() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev, dirty string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "+dirty"
			}
		}
	}
	if rev == "" {
		return ""
	}
	return rev + dirty
}

// String is the release and the commit, for logs and /meta.
func String() string {
	r, dirty := Revision(), ""
	if strings.HasSuffix(r, "+dirty") {
		r, dirty = strings.TrimSuffix(r, "+dirty"), "+dirty"
	}
	if len(r) > 12 {
		r = r[:12]
	}
	r += dirty
	if r == "" {
		return Release
	}
	return Release + " (" + r + ")"
}
