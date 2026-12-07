//go:build linux

package narwal

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func unixSetgroups(groups []uint32) error {
	g := make([]int, len(groups))
	for i, v := range groups {
		g[i] = int(v)
	}
	return unix.Setgroups(g)
}
func unixSetgid(gid int) error { return unix.Setgid(gid) }
func unixSetuid(uid int) error { return unix.Setuid(uid) }

// keepIDAttr starts the program in a second user namespace inside the box: the
// box's init keeps id 0 and the capabilities the mounts need, the program gets
// the id it was told to run as, and both land on the caller's one host id.
//
// The obvious shape - map that id onto the caller in the OUTER namespace - does
// not work: a mapping without id 0 loses its capabilities at the re-exec, and
// then the box cannot mount at all ("make mounts private: operation not
// permitted", measured 07.12.2026). This lives in the linux file because
// syscall.SysProcAttr has no such fields elsewhere; the Windows build compiles
// this package too, and it caught the first version of this function in user.go
// ("unknown field Cloneflags", CI run 47935568451).
func keepIDAttr(u userIDs) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: int(u.UID), HostID: 0, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: int(u.GID), HostID: 0, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
}
