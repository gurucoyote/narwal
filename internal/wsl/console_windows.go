//go:build windows

package wsl

import "golang.org/x/sys/windows"

// cpUTF8 is the code page the distribution writes and a console has to read.
const cpUTF8 = 65001

// ensureUTF8Console switches the console to UTF-8 for a terminal handover: with
// the decoding writer gone, the box's bytes arrive as they are, and a console on
// its old code page would show every umlaut as mojibake. Best effort - a console
// that refuses the change is not a reason to refuse the box.
func ensureUTF8Console() error {
	if err := windows.SetConsoleOutputCP(cpUTF8); err != nil {
		return err
	}
	return windows.SetConsoleCP(cpUTF8)
}
