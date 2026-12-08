package version

import "testing"

// A tag number is a release; everything Go might put in the build info instead
// is a working copy. The difference is what separates a support answer from a
// guess.
func TestIsRelease(t *testing.T) {
	for _, v := range []string{"v0.1.0", "v1.0.0", "v10.20.30"} {
		if !isRelease(v) {
			t.Errorf("%q should count as a release", v)
		}
	}
	for _, v := range []string{"", "(devel)", "dev", "0.1.0", "v0.1", "v0.1.0.0",
		"v0.1.0+dirty", "v0.0.0-20261207132125-f7669b30b6f3", "v0.1.0-rc1",
		"v0.1.x", "v.0.1"} {
		if isRelease(v) {
			t.Errorf("%q must not count as a release", v)
		}
	}
}

// The link flag wins over anything the toolchain stamped in.
func TestGetPrefersLinkFlag(t *testing.T) {
	old := Version
	defer func() { Version = old }()
	Version = "v0.1.0"
	if got := Get(); got != "v0.1.0" {
		t.Fatalf("Get() = %q, want v0.1.0", got)
	}
	if got := Line("narwal"); got != "narwal v0.1.0" {
		t.Fatalf("Line() = %q, want narwal v0.1.0", got)
	}
}

// Without the flag a test binary carries the module version of this working
// copy, or nothing at all; either way it must not claim to be a release.
func TestGetWithoutLinkFlagIsDev(t *testing.T) {
	old := Version
	defer func() { Version = old }()
	Version = ""
	if got := Get(); isRelease(got) {
		t.Fatalf("Get() = %q without a link flag; a working copy is not a release", got)
	}
}

// An embedded narwal names its host next to its own number, so a report from a
// run inside akmesh says both.
func TestLineNamesTheHost(t *testing.T) {
	oldV, oldH := Version, Host
	defer func() { Version, Host = oldV, oldH }()
	Version, Host = "v0.1.5", "akmesh v0.3.0"
	if got, want := Line("narwal"), "narwal v0.1.5 (in akmesh v0.3.0)"; got != want {
		t.Fatalf("Line() = %q, want %q", got, want)
	}
	Host = ""
	if got, want := Line("narwal"), "narwal v0.1.5"; got != want {
		t.Fatalf("Line() = %q, want %q", got, want)
	}
}
