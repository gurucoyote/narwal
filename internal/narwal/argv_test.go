//go:build linux

package narwal

import "testing"

// The second word decides: akmesh keeps the command name in argv, a standalone
// call does not. The file's own name is not part of the question - narwal-l90,
// where a release artefact renamed to narwal-0.1.4 started boxes whose init was
// rejected as "unknown command narwal".
func TestEmbeddedInReadsTheSecondWord(t *testing.T) {
	cases := []struct {
		argv []string
		want bool
	}{
		{[]string{"akmesh", "narwal", "run", "alpine"}, true},
		{[]string{"/usr/bin/akmesh", "narwal", "__init", "/tmp/b"}, true},
		{[]string{"narwal", "run", "alpine"}, false},
		{[]string{"/tmp/rel/narwal-0.1.4", "run", "alpine"}, false},
		{[]string{"/tmp/rel/narwal-0.1.4", "__init", "/tmp/b"}, false},
		{[]string{"narwal"}, false},
		{[]string{}, false},
		{[]string{"akmesh", "mount", "-t", "drvfs"}, false},
	}
	for _, c := range cases {
		if got := embeddedIn(c.argv); got != c.want {
			t.Errorf("embeddedIn(%q) = %v, want %v", c.argv, got, c.want)
		}
	}
}
