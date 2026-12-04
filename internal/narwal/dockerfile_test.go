package narwal

import (
	"reflect"
	"strings"
	"testing"
)

// A Dockerfile is read the way docker reads it: "#" comments, blank lines,
// backslash continuations, instruction names in any case. Everything that is not
// understood must be refused with the line number, because a silently ignored
// line would produce an image nobody described.
func TestParseDockerfile(t *testing.T) {
	src := `# a comment
FROM alpine:3.20

ENV   A=1  B=2
run echo hallo \
    und weiter
COPY a.txt /a.txt
CMD ["/bin/sh"]
`
	got, err := parseDockerfile(strings.NewReader(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []instruction{
		{name: "FROM", args: "alpine:3.20", line: 2},
		{name: "ENV", args: "A=1  B=2", line: 4},
		{name: "RUN", args: "echo hallo     und weiter", line: 5},
		{name: "COPY", args: "a.txt /a.txt", line: 7},
		{name: "CMD", args: `["/bin/sh"]`, line: 8},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("instructions differ\n got: %#v\nwant: %#v", got, want)
	}
}

func TestParseDockerfileRejectsUnknown(t *testing.T) {
	if _, err := parseDockerfile(strings.NewReader("FROM alpine\nFOO bar\n")); err == nil ||
		!strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), "FOO") {
		t.Fatalf("unknown instruction must be refused with its line, got %v", err)
	}
}

func TestParseDockerfileNeedsFromFirst(t *testing.T) {
	if _, err := parseDockerfile(strings.NewReader("RUN true\n")); err == nil ||
		!strings.Contains(err.Error(), "FROM") {
		t.Fatalf("a Dockerfile must start with FROM, got %v", err)
	}
}

// ARG and ENV are substituted in later instructions the way docker does it:
// ${NAME} and $NAME, and an unknown name stays as it is so that the failure
// shows up in the command that used it.
func TestExpandArgs(t *testing.T) {
	vars := map[string]string{"VER": "3.20", "GREETING": "hallo welt"}
	cases := map[string]string{
		"alpine:${VER}":    "alpine:3.20",
		"alpine:$VER":      "alpine:3.20",
		"echo ${GREETING}": "echo hallo welt",
		"echo ${UNKNOWN}":  "echo ${UNKNOWN}",
		"echo $UNKNOWN":    "echo $UNKNOWN",
		"echo \\$VER":      "echo $VER",
	}
	for in, want := range cases {
		if got := expandArgs(in, vars); got != want {
			t.Errorf("expandArgs(%q) = %q, want %q", in, got, want)
		}
	}
}
