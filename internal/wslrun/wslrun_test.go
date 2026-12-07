package wslrun

import (
	"bytes"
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
	var errb bytes.Buffer
	f, err := os.CreateTemp(t.TempDir(), "err")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	errb.Reset()
	_ = errb
	code := Run("narwal", []string{"run", "-it", "alpine"}, nil, f, f)
	if code != 2 {
		t.Fatalf("exit %d, want 2 for -it", code)
	}
	f.Close()
	data, _ := os.ReadFile(f.Name())
	if !strings.Contains(string(data), "needs a terminal") {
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

// TestBuildTagIsNoTerminalFlag: in build, -t names the tag. A first version
// looked at every "-t" and refused "narwal build -t x" with the terminal
// sentence, which is how a Windows build could never name an image
// (measured 07.12.2026).
func TestBuildTagIsNoTerminalFlag(t *testing.T) {
	if code, refused := refuseInteractive("narwal", []string{"build", "-t", "probe-img", `C:\\ctx`}, os.Stderr); refused {
		t.Fatalf("build -t was refused with exit %d", code)
	}
	if _, refused := refuseInteractive("narwal", []string{"run", "-it", "alpine"}, os.Stderr); !refused {
		t.Fatal("run -it was not refused")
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
