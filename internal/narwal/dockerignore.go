package narwal

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"git.site.quack-lab.dev/dave/gripgrep/glob"
)

// ignoreList is a compiled .dockerignore. The matching itself is gripgrep's
// gitignore engine rather than a second glob implementation: .dockerignore uses
// the same syntax as .gitignore (rooted patterns, "**", "!" re-includes,
// character classes, last match wins), and one tested matcher beats two that
// drift apart.
type ignoreList struct {
	set *glob.Set
}

// loadDockerignore reads the context's .dockerignore. A missing file is not an
// error: most projects have none. A broken rule is an error, because a silently
// dropped rule puts files into the image that nobody wanted there.
func loadDockerignore(contextDir string) (*ignoreList, error) {
	f, err := os.Open(filepath.Join(contextDir, ".dockerignore"))
	if os.IsNotExist(err) {
		return &ignoreList{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseDockerignore(f)
}

func parseDockerignore(r io.Reader) (*ignoreList, error) {
	var b glob.Builder
	sc := bufio.NewScanner(r)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(strings.TrimRight(sc.Text(), "\r"))
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if text == "!" {
			return nil, fmt.Errorf(".dockerignore line %d: \"!\" without a pattern", line)
		}
		b.Add(text)
		// Compiled per line so that a bad rule can name its line; a .dockerignore
		// has a handful of lines, not thousands.
		if _, err := b.Build(); err != nil {
			return nil, fmt.Errorf(".dockerignore line %d: %s: %w", line, text, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	set, err := b.Build()
	if err != nil {
		return nil, err
	}
	return &ignoreList{set: set}, nil
}

// ignored reports whether a slash-separated path from the context root is
// excluded. A path inside an excluded directory is excluded as well: gitignore
// only re-includes it when the directory itself is unignored.
func (l *ignoreList) ignored(rel string, isDir bool) bool {
	if l == nil || l.set == nil {
		return false
	}
	rel = path.Clean(strings.TrimPrefix(filepath.ToSlash(rel), "/"))
	if rel == "." || rel == "" {
		return false
	}
	switch l.set.Match([]byte(rel), isDir) {
	case glob.Ignored:
		return true
	case glob.Whitelisted:
		return false
	}
	for p := path.Dir(rel); p != "." && p != "/"; p = path.Dir(p) {
		if l.set.Match([]byte(p), true) == glob.Ignored {
			return true
		}
	}
	return false
}
