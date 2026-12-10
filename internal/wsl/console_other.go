//go:build !windows

package wsl

// ensureUTF8Console has nothing to do where there is no Windows console; the
// function exists so the terminal path reads the same on every platform.
func ensureUTF8Console() error { return nil }
