//go:build linux

package narwal

import "golang.org/x/sys/unix"

func unixSetgroups(groups []uint32) error {
	g := make([]int, len(groups))
	for i, v := range groups {
		g[i] = int(v)
	}
	return unix.Setgroups(g)
}
func unixSetgid(gid int) error { return unix.Setgid(gid) }
func unixSetuid(uid int) error { return unix.Setuid(uid) }
