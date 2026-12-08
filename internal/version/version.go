// Package version carries the release number a build reports.
//
// The number appears once, in the git tag; a build gets it at link time:
//
//	go build -ldflags "-X github.com/gurucoyote/narwal/internal/version.Version=v0.1.0"
//
// A plain build is a working copy and says "dev", so it cannot be mistaken for
// a release. A build through "go install ...@vX.Y.Z" carries no link flag; for
// that case the module version from the build info is used, and only when it is
// a plain vMAJOR.MINOR.PATCH - a pseudo-version says nothing about which
// release the code is, so it counts as a working copy.
package version

import (
	"fmt"
	"runtime/debug"
	"strings"
)

// Version is the release this build was cut from. Empty means: ask the build
// info, and fall back to "dev" when that has nothing to say.
var Version = ""

// Host names the binary that carries this one, when that is not the narwal
// command itself. akmesh embeds the command and stamps its own release here, so
// "narwal version" can say both: which narwal it is, and inside what.
var Host = ""

// Get is the number the binary reports.
func Get() string {
	if Version != "" {
		return Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && isRelease(bi.Main.Version) {
		return bi.Main.Version
	}
	return "dev"
}

// isRelease accepts vMAJOR.MINOR.PATCH and nothing else: no "+dirty", no
// pseudo-version, no branch name.
func isRelease(v string) bool {
	if !strings.HasPrefix(v, "v") {
		return false
	}
	parts := strings.Split(v[1:], ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

// Line is what "narwal version" prints: the name the binary answers to, then
// the number. "dev" says this is not a release instead of pretending.
func Line(name string) string {
	if Host != "" {
		return fmt.Sprintf("%s %s (in %s)", name, Get(), Host)
	}
	return fmt.Sprintf("%s %s", name, Get())
}
