package wslrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gurucoyote/narwal/internal/wsl"
)

// TestTranslate covers the paths a caller on Windows types. Without the mapping a
// bind mount of C:\x would point at a directory that does not exist inside the
// distribution (acmesh-4uu2).
func TestTranslate(t *testing.T) {
	cases := []struct{ in, want string }{
		{`C:\Users\benutzer\bild.jpg`, "/mnt/c/Users/benutzer/bild.jpg"},
		{`c:/temp/x`, "/mnt/c/temp/x"},
		{`\\wsl.localhost\narwal\root\box.tar`, "/root/box.tar"},
		{`\\wsl$\narwal\home\narwal`, "/home/narwal"},
		{`\\wsl.localhost\golang\root\x`, `\\wsl.localhost\golang\root\x`}, // another distribution is not ours
		// a name, not a path
		{"alpine", "alpine"},
		{"/root/already/linux", "/root/already/linux"},
	}
	for _, c := range cases {
		if got := translate(c.in, "narwal"); got != c.want {
			t.Fatalf("translate(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestInteractiveRefused: -it would hang without a terminal, so it is named as a
// limit instead of being tried.
func TestInteractiveRefused(t *testing.T) {
	// A terminal the caller does not have cannot be handed down: without a
	// console on stdin the call stops in docker's words and with docker's exit
	// code, instead of handing over a terminal nobody is on.
	f, err := os.CreateTemp(t.TempDir(), "err")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if code := Run("narwal", []string{"run", "-it", "alpine"}, nil, f, f); code != 1 {
		t.Fatalf("exit %d, want 1 for -it without a terminal", code)
	}
	data, _ := os.ReadFile(f.Name())
	if !strings.Contains(string(data), "the input device is not a TTY") {
		t.Fatalf("the limit is not named: %q", data)
	}
}

// stubWsl answers the calls the decision tree makes.
func stubWsl(t *testing.T, registered string, hasNarwal bool) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "wsl.exe")
	narwalTest := "exit 1"
	if hasNarwal {
		narwalTest = "exit 0"
	}
	script := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"-l) if [ \"$2\" = \"-v\" ]; then printf '  NAME  STATE  VERSION\\n  " + registered + "  Stopped  2\\n'; else printf '" + registered + "\\n'; fi;;\n" +
		"-d) if [ \"$5\" = \"--exec\" ] && [ \"$7\" = \"version\" ]; then " + narwalTest + "; fi;;\n" +
		"esac\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wsl.SetCommandForTest(exe))
}

// TestNoDistributionWithoutTerminal: a harness gets a sentence and an exit code,
// never a prompt (acmesh-4uu2).
func TestNoDistributionWithoutTerminal(t *testing.T) {
	stubWsl(t, "Ubuntu-24.04", false)
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	code := Run("narwal", []string{"ps"}, nil, out, out)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	data, _ := os.ReadFile(out.Name())
	text := string(data)
	if !strings.Contains(text, "narwal wsl-init") {
		t.Fatalf("the way out is not named: %q", text)
	}
	if !strings.Contains(text, "Ubuntu-24.04") {
		t.Fatalf("the registered names are missing: %q", text)
	}
}

// TestNoWslAtAll: the machine may have no WSL; that must read as a fact about the
// machine, not as a broken box.
func TestNoWslAtAll(t *testing.T) {
	t.Cleanup(wsl.SetCommandForTest("/nonexistent/wsl.exe"))
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	code := Run("narwal", []string{"ps"}, nil, out, out)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	data, _ := os.ReadFile(out.Name())
	if !strings.Contains(string(data), "not available") || !strings.Contains(string(data), "Linux namespaces") {
		t.Fatalf("unclear message: %q", data)
	}
}

// TestDistributionWithoutNarwal: a distribution that is not ours cannot run boxes.
func TestDistributionWithoutNarwal(t *testing.T) {
	stubWsl(t, "narwal", false)
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	t.Setenv(DistroEnv, "")
	code := Run("narwal", []string{"ps"}, nil, out, out)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	data, _ := os.ReadFile(out.Name())
	if !strings.Contains(string(data), "no /bin/narwal") {
		t.Fatalf("unclear message: %q", data)
	}
}

// TestTerminalFlags: in build, -t names the tag; in run and exec it asks for a
// terminal. Without one on stdin that is refused with docker's sentence and exit
// 1, because a terminal nobody is on hangs the program instead of helping it.
func TestTerminalFlags(t *testing.T) {
	if wantsTTY([]string{"build", "-t", "probe-img", `C:\\ctx`}) {
		t.Fatal("build -t is a tag, not a terminal")
	}
	for _, a := range [][]string{
		{"run", "-it", "alpine"},
		{"run", "-t", "alpine"},
		{"run", "-ti", "alpine"},
		{"exec", "--tty", "box", "sh"},
	} {
		if !wantsTTY(a) {
			t.Fatalf("%v: wantsTTY = false", a)
		}
	}
	if wantsTTY([]string{"ps"}) || wantsTTY([]string{"run", "alpine"}) {
		t.Fatal("a call without -t asked for a terminal")
	}

	// A pipe is no terminal, so the call stops before it reaches wsl.exe.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	log, err := os.CreateTemp(t.TempDir(), "err.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if code := Run("narwal", []string{"run", "-it", "alpine"}, r, log, log); code != 1 {
		t.Fatalf("pipe on stdin: exit %d, want 1", code)
	}
	data, _ := os.ReadFile(log.Name())
	if !strings.Contains(string(data), "the input device is not a TTY") {
		t.Fatalf("unclear message: %q", data)
	}
}

// TestDriveLetters: only a letter, a colon and a separator name a drive.
func TestDriveLetters(t *testing.T) {
	got := driveLetters([]string{`D:\ctx`, `c:/x`, `probe-img:latest`, `localhost:5000/x`, `-t`, `E:\`})
	want := []byte{'D', 'C', 'E'}
	if string(got) != string(want) {
		t.Fatalf("driveLetters = %q, want %q", got, want)
	}
}
