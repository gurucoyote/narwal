package narwal

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// instruction is one line of a Dockerfile after continuations have been joined.
type instruction struct {
	name string // upper case, as docker normalises it
	args string // what follows the name, inner spacing kept
	line int    // the line the instruction starts on, for error messages
}

// knownInstructions is what this build understands. A line outside this set is
// refused with its line number: an ignored instruction would give an image that
// does not do what its Dockerfile says.
var knownInstructions = map[string]bool{
	"FROM": true, "ARG": true, "ENV": true, "RUN": true, "COPY": true, "ADD": true,
	"WORKDIR": true, "CMD": true, "ENTRYPOINT": true, "EXPOSE": true,
	"USER": true, "LABEL": true, "MAINTAINER": true, "HEALTHCHECK": true,
}

// parseDockerfile reads a Dockerfile: "#" comments, blank lines and backslash
// continuations are resolved, instruction names are taken in any case.
func parseDockerfile(r io.Reader) ([]instruction, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var out []instruction
	var pending strings.Builder
	startLine := 0
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimRight(sc.Text(), "\r")
		trimmed := strings.TrimSpace(text)
		if pending.Len() == 0 {
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			startLine = line
		}
		if strings.HasSuffix(strings.TrimRight(text, " "), "\\") {
			pending.WriteString(strings.TrimSuffix(strings.TrimRight(text, " "), "\\"))
			continue
		}
		pending.WriteString(text)
		ins, err := splitInstruction(pending.String(), startLine)
		pending.Reset()
		if err != nil {
			return nil, err
		}
		out = append(out, ins)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if pending.Len() > 0 {
		ins, err := splitInstruction(pending.String(), startLine)
		if err != nil {
			return nil, err
		}
		out = append(out, ins)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the Dockerfile is empty")
	}
	seenFrom := false
	for _, ins := range out {
		if ins.name == "FROM" {
			seenFrom = true
			break
		}
		if ins.name != "ARG" && !seenFrom {
			return nil, fmt.Errorf("line %d: the Dockerfile must start with FROM (or ARG before it), not %s", ins.line, ins.name)
		}
	}
	return out, nil
}

// splitInstruction separates the name from its arguments. The name is upper
// cased; the arguments keep their inner spacing, which matters for ENV and for
// the shell command of RUN.
func splitInstruction(text string, line int) (instruction, error) {
	s := strings.TrimSpace(text)
	name := s
	args := ""
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		name, args = s[:i], strings.TrimSpace(s[i+1:])
	}
	up := strings.ToUpper(name)
	if !knownInstructions[up] {
		return instruction{}, fmt.Errorf("line %d: unknown instruction %s", line, name)
	}
	return instruction{name: up, args: args, line: line}, nil
}

var argName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)

// expandArgs replaces ${NAME} and $NAME with known values. An unknown name is
// left untouched on purpose: the command then fails visibly instead of running
// with an empty value nobody expected.
func expandArgs(s string, vars map[string]string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) && s[i+1] == '$' {
			b.WriteByte('$')
			i++
			continue
		}
		if c != '$' {
			b.WriteByte(c)
			continue
		}
		if i+1 < len(s) && s[i+1] == '{' {
			end := strings.IndexByte(s[i+2:], '}')
			if end < 0 {
				b.WriteByte(c)
				continue
			}
			name := s[i+2 : i+2+end]
			if v, ok := vars[name]; ok {
				b.WriteString(v)
			} else {
				b.WriteString(s[i : i+2+end+1])
			}
			i += 2 + end
			continue
		}
		rest := s[i+1:]
		name := argName.FindString(rest)
		if name == "" {
			b.WriteByte(c)
			continue
		}
		if v, ok := vars[name]; ok {
			b.WriteString(v)
		} else {
			b.WriteString("$" + name)
		}
		i += len(name)
	}
	return b.String()
}
