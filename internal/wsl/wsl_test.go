package wsl

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseList(t *testing.T) {
	text := "  NAME            STATE           VERSION\r\n" +
		"* Ubuntu-24.04    Running         2\r\n" +
		"  narwal          Stopped         2\r\n"
	ds := parseList(text)
	if len(ds) != 2 {
		t.Fatalf("%d distributions, want 2 (%+v)", len(ds), ds)
	}
	if ds[0].Name != "Ubuntu-24.04" || !ds[0].Default || ds[0].Version != 2 || ds[0].State != "Running" {
		t.Fatalf("first: %+v", ds[0])
	}
	if ds[1].Name != "narwal" || ds[1].Default || ds[1].State != "Stopped" {
		t.Fatalf("second: %+v", ds[1])
	}
}

// TestDecodeUTF16: wsl.exe writes UTF-16LE, so every letter arrives with a NUL
// next to it; a parser that reads the bytes as text sees "a\0k\0m\0...".
func TestDecodeUTF16(t *testing.T) {
	raw := []byte{'n', 0, 'a', 0, 'r', 0, 'w', 0, 'a', 0, 'l', 0}
	if got := decode(raw); got != "narwal" {
		t.Fatalf("decode = %q, want narwal", got)
	}
	if got := decode([]byte("narwal")); got != "narwal" {
		t.Fatalf("plain text changed: %q", got)
	}
}

// writeStub puts a script where wsl.exe would be and records every call.
func writeStub(t *testing.T) (calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	stub := filepath.Join(dir, "wsl.exe")
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> " + calls + "\n" +
		"case \"$1\" in\n" +
		"-l) if [ \"$2\" = \"-v\" ]; then printf '  NAME  STATE  VERSION\\n* narwal  Stopped  2\\n'; else printf 'narwal\\n'; fi;;\n" +
		"esac\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetCommandForTest(stub))
	return calls
}

func readCalls(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestResolvePrefersTheNamed(t *testing.T) {
	writeStub(t)
	got, err := Resolve("narwal")
	if err != nil || got != "narwal" {
		t.Fatalf("Resolve(narwal) = %q, %v", got, err)
	}
}

func TestResolveWithoutNameTakesAkmesh(t *testing.T) {
	writeStub(t)
	got, err := Resolve("")
	if err != nil || got != "narwal" {
		t.Fatalf("Resolve(\"\") = %q, %v", got, err)
	}
}

// TestResolveNamesWhatIsThere: a wrong name must not end in a silent fallback.
func TestResolveNamesWhatIsThere(t *testing.T) {
	writeStub(t)
	_, err := Resolve("golang")
	if err == nil {
		t.Fatal("an unknown distribution must fail")
	}
	if !strings.Contains(err.Error(), "narwal") {
		t.Fatalf("the error does not list the registered names: %v", err)
	}
}

// TestAvailableOnThisHost: without a wsl.exe the package must say so instead of
// calling a program that is not there.
func TestAvailableOnThisHost(t *testing.T) {
	t.Cleanup(SetCommandForTest("/nonexistent/wsl.exe"))
	err := Available()
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("Available = %v, want a message about the missing program", err)
	}
}

// TestListWithoutProgram: a missing wsl.exe must say "not available" here too,
// not only in Available. The akmesh battery checks that wording, so the raw
// "exec: wsl.exe: executable file not found in $PATH" is not enough
// (acmesh-utcw).
func TestListWithoutProgram(t *testing.T) {
	t.Cleanup(SetCommandForTest("/nonexistent/wsl.exe"))
	_, err := List()
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("List = %v, want a message about the missing program", err)
	}
}

// TestRunPassesThrough: the user and the command reach wsl.exe in that order.
func TestRunPassesThrough(t *testing.T) {
	calls := writeStub(t)
	var out, errb bytes.Buffer
	if code := Run("narwal", "root", []string{"/bin/narwal", "narwal", "ps"}, nil, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	logged := readCalls(t, calls)
	if !strings.Contains(logged, "-d narwal -u root --exec /bin/narwal narwal ps") {
		t.Fatalf("call: %q", logged)
	}
}

// TestDecodeWriter: wsl.exe streams UTF-16LE, and a raw pass-through is what made
// its error messages unreadable (measured 04.12.2026).
func TestDecodeWriter(t *testing.T) {
	var out bytes.Buffer
	d := newDecodeWriter(&out)
	// UTF-16, split in the middle of a character, like a pipe does.
	pair := []byte{'a', 0, 'b', 0}
	for i := 0; i < 200; i++ {
		if _, err := d.Write(pair); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Write([]byte{';', 0, 'c'}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	d.Flush()
	got := out.String()
	if !strings.HasPrefix(got, "abab") || !strings.HasSuffix(got, ";c") {
		t.Fatalf("decode = %q", got)
	}
	if strings.ContainsRune(got, 0) {
		t.Fatalf("NUL bytes survived: %q", got)
	}

	// A child's UTF-8 must come through untouched: wsl.exe relays it as is.
	var raw bytes.Buffer
	r := newDecodeWriter(&raw)
	text := strings.Repeat("Zeile mit Umlauten: äöü\n", 40)
	if _, err := r.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	r.Flush()
	if raw.String() != text {
		t.Fatalf("UTF-8 was changed: %q", raw.String()[:40])
	}
}
