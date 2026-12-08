//go:build linux

package narwal

import (
	"strings"
	"testing"
)

// sethostname takes 63 bytes. testcontainers names its reaper "reaper_" plus a
// 64 character session id, so the box died in its init with exit 125 before a
// single byte of ryuk ran (measured 08.12.2026). A name that fits stays as it
// is; a name that cannot be a hostname is cut and cleaned.
func TestBoxHostnameFitsTheKernel(t *testing.T) {
	long := "reaper_" + strings.Repeat("a1b2c3d4", 8)
	if got := boxHostname(long); len(got) > 63 {
		t.Errorf("boxHostname(%q) = %q, %d bytes, the kernel takes 63", long, got, len(got))
	}
	if got := boxHostname("reaper_" + strings.Repeat("a1b2c3d4", 8)); got != long[:63] {
		t.Errorf("boxHostname cut to %q, want %q", got, long[:63])
	}
	if got := boxHostname("web"); got != "web" {
		t.Errorf("a name that fits was changed: %q", got)
	}
	if got := boxHostname(""); got != "narwal" {
		t.Errorf("an empty name became %q, want narwal", got)
	}
	if got := boxHostname("pfad/mit schraeg"); strings.ContainsAny(got, " /") {
		t.Errorf("boxHostname left forbidden characters in %q", got)
	}
	if got := boxHostname("-"); got != "narwal" {
		t.Errorf("a name of only delimiters became %q, want narwal", got)
	}
}
