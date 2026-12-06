package wslcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gurucoyote/narwal/internal/wsl"
)

// stub puts a script where wsl.exe would be. It answers -l and records calls.
func stub(t *testing.T, registered string) (calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	exe := filepath.Join(dir, "wsl.exe")
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> " + calls + "\n" +
		"if [ \"$1\" = \"--import\" ]; then cat \"$4\" > " + calls + ".tar; fi\n" +
		"case \"$1\" in\n" +
		"-l) if [ \"$2\" = \"-v\" ]; then printf '  NAME  STATE  VERSION\\n  " + registered + "  Stopped  2\\n'; else printf '" + registered + "\\n'; fi;;\n" +
		"esac\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wsl.SetCommandForTest(exe))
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

// TestInitImportsThenWritesConf: the order matters. The import has to finish
// before wslconf can write into the new distribution, and the terminate is what
// makes WSL read the file at the next start (acmesh-4uu2).
func TestInitImportsThenWritesConf(t *testing.T) {
	calls := stub(t, "Ubuntu-24.04")
	dir := t.TempDir()
	tar := filepath.Join(dir, "narwal-wsl.tar")
	if err := os.WriteFile(tar, []byte("rootfs"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALAPPDATA", filepath.Join(dir, "local"))

	var out, errb bytes.Buffer
	code := Init([]string{"--tar", tar, "--hostname", "akbox"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	logged := readCalls(t, calls)
	importAt := strings.Index(logged, "--import narwal")
	confAt := strings.Index(logged, "-d narwal -u root --exec /bin/narwal wslconf --user narwal --hostname akbox")
	termAt := strings.Index(logged, "--terminate narwal")
	if importAt < 0 || confAt < 0 || termAt < 0 {
		t.Fatalf("a step is missing: %q", logged)
	}
	if !(importAt < confAt && confAt < termAt) {
		t.Fatalf("wrong order: %q", logged)
	}
	if !strings.Contains(logged, "--version 2") {
		t.Fatalf("version 2 not passed: %q", logged)
	}
}

// TestInitRefusesAnExistingName: overwriting a distribution silently would
// destroy whatever is in it.
func TestInitRefusesAnExistingName(t *testing.T) {
	stub(t, "narwal")
	tar := filepath.Join(t.TempDir(), "x.tar")
	if err := os.WriteFile(tar, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Init([]string{"--tar", tar}, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "already registered") {
		t.Fatalf("stderr: %q", errb.String())
	}
}

func TestInitRefusesVersion1(t *testing.T) {
	stub(t, "Ubuntu-24.04")
	var out, errb bytes.Buffer
	if code := Init([]string{"--version", "1"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2; stderr %q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "boxes need 2") {
		t.Fatalf("stderr: %q", errb.String())
	}
}

// TestDeleteAsksFirst: --unregister deletes the disk, so a plain invocation must
// not do it by accident.
func TestDeleteAsksFirst(t *testing.T) {
	calls := stub(t, "narwal")
	var out, errb bytes.Buffer
	if code := Delete(nil, strings.NewReader("n\n"), &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1 for a refused question", code)
	}
	if strings.Contains(readCalls(t, calls), "--unregister") {
		t.Fatalf("the distribution was removed although the answer was no: %q", readCalls(t, calls))
	}
}

func TestDeleteWithYesRemovesIt(t *testing.T) {
	calls := stub(t, "narwal")
	var out, errb bytes.Buffer
	if code := Delete([]string{"--yes"}, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(readCalls(t, calls), "--unregister narwal") {
		t.Fatalf("no unregister call: %q", readCalls(t, calls))
	}
}

func TestListPrintsTheTable(t *testing.T) {
	stub(t, "narwal")
	var out, errb bytes.Buffer
	if code := List(nil, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "narwal") {
		t.Fatalf("the distribution is missing: %q", out.String())
	}
}

// TestDefaultNeedsARegisteredName: a typo must not set Windows' default to
// something that does not exist.
func TestDefaultNeedsARegisteredName(t *testing.T) {
	calls := stub(t, "narwal")
	var out, errb bytes.Buffer
	if code := Default([]string{"golan"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if strings.Contains(readCalls(t, calls), "--set-default") {
		t.Fatal("a wrong name reached wsl --set-default")
	}
}

func TestConfWritesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wsl.conf")
	var out, errb bytes.Buffer
	if code := Conf([]string{"--path", path, "--user", "narwal", "--no-automount", "--systemd"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"[user]\ndefault=narwal", "[automount]\nenabled=false", "[boot]\nsystemd=true"} {
		if !strings.Contains(text, want) {
			t.Fatalf("%q missing in %q", want, text)
		}
	}
	if strings.Contains(text, "interop") {
		t.Fatalf("a section nobody asked for: %q", text)
	}
}

// TestHelpDoesNotCallWsl: --help must work on a machine without WSL at all.
func TestHelpDoesNotCallWsl(t *testing.T) {
	t.Cleanup(wsl.SetCommandForTest("/nonexistent/wsl.exe"))
	for name, fn := range map[string]func([]string, *bytes.Buffer, *bytes.Buffer) int{
		"wsl-init":    func(a []string, o, e *bytes.Buffer) int { return Init(a, o, e) },
		"wsl-list":    func(a []string, o, e *bytes.Buffer) int { return List(a, o, e) },
		"wsl-default": func(a []string, o, e *bytes.Buffer) int { return Default(a, o, e) },
	} {
		var out, errb bytes.Buffer
		if code := fn([]string{"--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "usage:") {
			t.Fatalf("%s --help: exit %d, out %q", name, code, out.String())
		}
	}
}

// TestInitUsesEmbeddedTar: a binary that carries its rootfs writes it out for
// the import and takes it away again, so wsl-init needs no file next to it.
func TestInitUsesEmbeddedTar(t *testing.T) {
	calls := stub(t, "Ubuntu-24.04")
	dir := t.TempDir()
	t.Setenv("LOCALAPPDATA", filepath.Join(dir, "local"))
	SetEmbeddedTar([]byte("rootfs-from-embed"))
	t.Cleanup(func() { SetEmbeddedTar(nil) })

	var out, errb bytes.Buffer
	code := Init(nil, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	imported, err := os.ReadFile(calls + ".tar")
	if err != nil {
		t.Fatalf("no import happened: %v", err)
	}
	if string(imported) != "rootfs-from-embed" {
		t.Fatalf("imported %q, want the embedded rootfs", imported)
	}
	logged := readCalls(t, calls)
	for _, line := range strings.Split(strings.TrimSpace(logged), "\n") {
		if !strings.HasPrefix(line, "--import ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			t.Fatalf("unclear import line: %q", line)
		}
		if _, err := os.Stat(fields[3]); !os.IsNotExist(err) {
			t.Fatalf("the written tar stays behind: %v", err)
		}
	}
}
