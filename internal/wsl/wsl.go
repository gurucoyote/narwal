// Package wsl talks to the Windows Subsystem for Linux: which distributions are
// registered, how to start a command inside one, and how to import or remove
// one. Nothing here is platform-tagged, so a test can drive the whole package
// with a stub script where wsl.exe would be - the same way the winget code does.
package wsl

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// command is the program name, a variable so a test can put a stub there.
var command = "wsl.exe"

// SetCommandForTest points the package at a stub script and returns the way back.
// The tests for the commands live in another package, and a stub is the only way
// to check what these calls look like without a Windows host.
func SetCommandForTest(path string) (restore func()) {
	old := command
	command = path
	return func() { command = old }
}

// Distro is one line of "wsl.exe -l -v".
type Distro struct {
	Name    string
	State   string
	Version int
	Default bool
}

// Available reports whether the subsystem can be used at all. A machine without
// WSL, or with the feature switched off, fails here and not somewhere deeper.
func Available() error {
	if _, err := exec.LookPath(command); err != nil {
		return notAvailable(err)
	}
	var out, errb bytes.Buffer
	c := exec.Command(command, "-l", "-q")
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(decode(errb.Bytes()))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("wsl.exe cannot list distributions: %s", msg)
	}
	return nil
}

// decode reads wsl.exe's output. The tool writes UTF-16LE, so every ASCII letter
// comes with a NUL byte next to it; some builds answer in the console code page
// instead, which this leaves alone.
func decode(b []byte) string {
	if !bytes.ContainsRune(b, 0) {
		return string(b)
	}
	var sb strings.Builder
	for i := 0; i+1 < len(b); i += 2 {
		r := rune(b[i]) | rune(b[i+1])<<8
		if r == 0 {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// notAvailable is the message a machine without WSL gets. The raw error names
// $PATH and a program name, which reads like a broken install; what the caller
// needs to know is that the subsystem is not there (acmesh-utcw).
func notAvailable(err error) error {
	return fmt.Errorf("wsl.exe is not available on this machine (%v)", err)
}

// List parses "wsl.exe -l -v": a header line, then one line per distribution,
// the default one marked with a star in the first column.
func List() ([]Distro, error) {
	if _, err := exec.LookPath(command); err != nil {
		return nil, notAvailable(err)
	}
	var out, errb bytes.Buffer
	c := exec.Command(command, "-l", "-v")
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(decode(errb.Bytes()))
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("wsl.exe -l -v: %s", msg)
	}
	return parseList(decode(out.Bytes())), nil
}

func parseList(text string) []Distro {
	var out []Distro
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		d := Distro{}
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "*" {
			d.Default = true
			fields = fields[1:]
		}
		if len(fields) == 0 {
			continue
		}
		// The header says NAME STATE VERSION; anything with a numeric last
		// field is a distribution.
		version, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			continue
		}
		d.Name = fields[0]
		d.Version = version
		if len(fields) >= 3 {
			d.State = strings.Join(fields[1:len(fields)-1], " ")
		}
		out = append(out, d)
	}
	return out
}

// Names is the short form: just the distribution names, for messages.
func Names() ([]string, error) {
	ds, err := List()
	if err != nil {
		return nil, err
	}
	names := make([]string, len(ds))
	for i, d := range ds {
		names[i] = d.Name
	}
	return names, nil
}

// Registered reports whether a distribution of that name exists.
func Registered(name string) (bool, error) {
	names, err := Names()
	if err != nil {
		return false, err
	}
	for _, n := range names {
		if strings.EqualFold(n, name) {
			return true, nil
		}
	}
	return false, nil
}

// Resolve picks the distribution to use: the one the caller named, otherwise a
// registered "narwal", otherwise an error that lists what is there. A silent
// choice is a wrong choice - the caller may be about to put files into it.
func Resolve(explicit string) (string, error) {
	if explicit != "" {
		ok, err := Registered(explicit)
		if err != nil {
			return "", err
		}
		if !ok {
			names, _ := Names()
			return "", fmt.Errorf("no WSL distribution named %q; registered: %s", explicit, listOrNone(names))
		}
		return explicit, nil
	}
	ok, err := Registered("narwal")
	if err != nil {
		return "", err
	}
	if ok {
		return "narwal", nil
	}
	names, _ := Names()
	return "", fmt.Errorf("no narwal distribution in WSL; registered: %s\ncreate one with: narwal wsl-init", listOrNone(names))
}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// Run starts a command inside a distribution and hands the three streams through.
// The exit code is the one the Linux side ended with.
func Run(distro, user string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	out := newDecodeWriter(stdout)
	errOut := newDecodeWriter(stderr)
	code := run(argvOf(distro, user, args), stdin, out, errOut)
	out.Flush()
	errOut.Flush()
	return code
}

// RunTTY is Run without the decoding in between: the caller's own handles go to
// wsl.exe unchanged, which is the only thing that keeps them a console - and a
// console is what makes wsl.exe give the distribution a terminal (measured
// 09.12.2026: with pipes the box saw a pipe on stdin, with the console handles a
// tty). The price: wsl.exe's own messages stay UTF-16, so the code page is set
// to UTF-8 here, best effort.
func RunTTY(distro, user string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	_ = ensureUTF8Console()
	return run(argvOf(distro, user, args), stdin, stdout, stderr)
}

// argvOf is the same call shape for both: --exec starts the program itself, with
// the arguments as they are. The "--" form would hand the whole line to /bin/sh
// -c first, which is why a distribution would need a shell at all; this one does
// not.
func argvOf(distro, user string, args []string) []string {
	argv := []string{"-d", distro, "-u", user, "--exec"}
	return append(argv, args...)
}

func run(argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	exe, err := exec.LookPath(command)
	if err != nil {
		fmt.Fprintf(stderr, "wsl: cannot start %s: %v\n", command, err)
		return 127
	}
	out := newDecodeWriter(stdout)
	errOut := newDecodeWriter(stderr)
	c := exec.Command(exe, argv...)
	c.Stdin, c.Stdout, c.Stderr = stdin, out, errOut
	runErr := c.Run()
	out.Flush()
	errOut.Flush()
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			code := ee.ExitCode()
			// Windows reports -1 as 0xFFFFFFFF (and this build sees it as a
			// large positive number); a shell wants 1 for "failed".
			if code < 0 || code > 255 {
				code = 1
			}
			return code
		}
		fmt.Fprintf(stderr, "wsl: %v\n", runErr)
		return 1
	}
	return 0
}

// decodeWriter passes wsl.exe's output through - but wsl.exe writes its OWN
// messages in UTF-16LE while relaying a child's output unchanged. A blanket
// decode turned the second into mojibake, a blanket pass-through turned the first
// into "D\0a\0s\0 ..." (both measured 04.12.2026). So the first bytes decide:
// NUL-heavy means UTF-16, anything else is passed through.
type decodeWriter struct {
	w      io.Writer
	mode   int // 0 unknown, 1 raw, 2 utf16
	buf    []byte
	odd    byte
	hasOdd bool
}

const (
	modeUnknown = 0
	modeRaw     = 1
	modeUTF16   = 2
)

func newDecodeWriter(w io.Writer) *decodeWriter { return &decodeWriter{w: w} }

func (d *decodeWriter) Write(p []byte) (int, error) {
	n := len(p)
	if d.mode == modeRaw {
		return d.w.Write(p)
	}
	d.buf = append(d.buf, p...)
	if d.mode == modeUnknown && len(d.buf) < 512 {
		return n, nil
	}
	if err := d.flushMode(); err != nil {
		return 0, err
	}
	return n, nil
}

func (d *decodeWriter) flushMode() error {
	if d.mode == modeUnknown {
		odd := 0
		for i := 1; i < len(d.buf) && i < 2048; i += 2 {
			if d.buf[i] == 0 {
				odd++
			}
		}
		if odd > len(d.buf)/8 {
			d.mode = modeUTF16
		} else {
			d.mode = modeRaw
		}
	}
	if d.mode == modeRaw {
		_, err := d.w.Write(d.buf)
		d.buf = nil
		return err
	}
	return d.writeUTF16()
}

func (d *decodeWriter) writeUTF16() error {
	p := d.buf
	d.buf = nil
	if d.hasOdd {
		p = append([]byte{d.odd}, p...)
		d.hasOdd = false
	}
	if len(p)%2 == 1 {
		d.odd = p[len(p)-1]
		d.hasOdd = true
		p = p[:len(p)-1]
	}
	if len(p) == 0 {
		return nil
	}
	var sb strings.Builder
	for i := 0; i+1 < len(p); i += 2 {
		r := rune(p[i]) | rune(p[i+1])<<8
		if r == 0 {
			continue
		}
		sb.WriteRune(r)
	}
	_, err := io.WriteString(d.w, sb.String())
	return err
}

// Flush writes what is left: the undecided first block, or a lone last byte.
func (d *decodeWriter) Flush() {
	if err := d.flushMode(); err != nil {
		return
	}
	if d.mode == modeUTF16 && d.hasOdd && d.w != nil {
		fmt.Fprintf(d.w, "%c", d.odd)
		d.hasOdd = false
	}
}

// Import takes a rootfs tar and registers it as a new distribution.
func Import(name, dir, tar string, version int, stdout, stderr io.Writer) int {
	return run([]string{"--import", name, dir, tar, "--version", strconv.Itoa(version)}, nil, stdout, stderr)
}

// Unregister deletes a distribution, its VHD included.
func Unregister(name string, stdout, stderr io.Writer) int {
	return run([]string{"--unregister", name}, nil, stdout, stderr)
}

// SetDefault marks a distribution as the one a bare "wsl" starts.
func SetDefault(name string, stdout, stderr io.Writer) int {
	return run([]string{"--set-default", name}, nil, stdout, stderr)
}

// Terminate stops a distribution's processes. It is what makes /etc/wsl.conf take
// effect after an import: the file is read when the distribution starts.
func Terminate(name string, stdout, stderr io.Writer) int {
	return run([]string{"--terminate", name}, nil, stdout, stderr)
}
