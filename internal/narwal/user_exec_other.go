//go:build !linux

package narwal

import "errors"

// Boxes need Linux; these exist so the package still builds and the checks
// still run on the other systems.
var errNotLinux = errors.New("narwal needs Linux to drop privileges")

func unixSetgroups(groups []uint32) error { return errNotLinux }
func unixSetgid(gid int) error            { return errNotLinux }
func unixSetuid(uid int) error            { return errNotLinux }
