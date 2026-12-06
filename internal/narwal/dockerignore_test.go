//go:build linux

package narwal

import (
	"strings"
	"testing"
)

// A .dockerignore decides what COPY may see. The syntax is docker's, so the
// cases here are the ones from docker's own documentation: comments, negation,
// rooted patterns, "**" crossing directories, and a directory pattern that also
// covers everything below it.
func TestDockerignoreMatching(t *testing.T) {
	src := `# Kommentar
*.log
!keep.log
node_modules
**/tmp
/build
docs/**
`
	list, err := parseDockerignore(strings.NewReader(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cases := []struct {
		path  string
		isDir bool
		want  bool
	}{
		{"a.log", false, true},
		{"sub/a.log", false, true}, // a pattern without "/" matches at any depth
		{"keep.log", false, false}, // re-included by "!keep.log"
		{"node_modules", true, true},
		{"node_modules/a.js", false, true}, // a directory pattern covers its contents
		{"x/tmp", true, true},
		{"x/y/tmp", true, true},
		{"build", true, true},
		{"sub/build", true, false}, // a leading "/" roots the pattern
		{"docs/a/b.md", false, true},
		{"app.txt", false, false},
		{"dir/file[1].txt", false, false},
	}
	for _, c := range cases {
		if got := list.ignored(c.path, c.isDir); got != c.want {
			t.Errorf("ignored(%q, dir=%v) = %v, want %v", c.path, c.isDir, got, c.want)
		}
	}
}

func TestDockerignoreEmptyAndMissing(t *testing.T) {
	if l, err := loadDockerignore(t.TempDir()); err != nil || l.ignored("a.txt", false) {
		t.Fatalf("a missing .dockerignore must ignore nothing: %v %v", l, err)
	}
}

// A broken rule must stop the build: a rule that silently matches nothing would
// put files into the image that the author believes are excluded.
func TestDockerignoreBrokenRule(t *testing.T) {
	// The engine is gripgrep's gitignore parser; it refuses what git refuses,
	// e.g. a dangling escape or an unclosed alternate group. An unclosed
	// character class is not an error there but a literal "[" (probed).
	if _, err := parseDockerignore(strings.NewReader("trailing\\\n")); err == nil {
		t.Fatal("a dangling backslash must be refused")
	}
	if _, err := parseDockerignore(strings.NewReader("a{b\n")); err == nil {
		t.Fatal("an unclosed alternate group must be refused")
	}
	if _, err := parseDockerignore(strings.NewReader("!\n")); err == nil {
		t.Fatal("a bare ! must be refused")
	}
}
