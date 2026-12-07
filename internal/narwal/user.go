package narwal

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// userIDs is what a box needs to drop root: the ids are plain numbers, the
// names come from the image's own /etc/passwd. The parent resolves them against
// the image before the box starts, because the user namespace has to map these
// ids and a mapping cannot be added after the fact.
type userIDs struct {
	UID    uint32
	GID    uint32
	Groups []uint32
}

func (u userIDs) isRoot() bool { return u.UID == 0 && u.GID == 0 }

// The paths a lookup without an image root reads; tests point them at a fixture.
var passwdPath = "/etc/passwd"
var groupPath = "/etc/group"

// resolveUser turns "1000", "1000:1000", "app" or "app:staff" into ids, against
// the image mounted at root. An empty root means the running system, which the
// tests use.
func resolveUser(root, spec string) (userIDs, error) {
	var out userIDs
	if spec == "" {
		return out, nil
	}
	pw, gr := passwdPath, groupPath
	if root != "" {
		pw = filepath.Join(root, "etc", "passwd")
		gr = filepath.Join(root, "etc", "group")
	}

	userPart, groupPart, hasGroup := strings.Cut(spec, ":")
	if userPart == "" {
		return out, fmt.Errorf("user %q has an empty user part", spec)
	}

	if uid, err := strconv.ParseUint(userPart, 10, 32); err == nil {
		out.UID = uint32(uid)
	} else {
		acct, err := lookupAccount(pw, userPart, 0)
		if err != nil {
			return out, err
		}
		out.UID, out.GID = acct.uid, acct.gid
	}

	switch {
	case hasGroup && groupPart == "":
		return out, fmt.Errorf("user %q names a group after the colon but leaves it empty", spec)
	case hasGroup:
		if gid, err := strconv.ParseUint(groupPart, 10, 32); err == nil {
			out.GID = uint32(gid)
		} else {
			gid, err := lookupGroup(gr, groupPart)
			if err != nil {
				return out, err
			}
			out.GID = gid
		}
	case out.GID == 0:
		// A bare id: take the primary group when the image knows the account,
		// otherwise the same number as the id. Predictable beats silent root.
		if acct, err := lookupAccount(pw, "", out.UID); err == nil {
			out.GID = acct.gid
		} else {
			out.GID = out.UID
		}
	}

	// The supplementary groups of the account, so membership in "wheel" or
	// "docker" inside the image means something.
	if acct, err := lookupAccount(pw, "", out.UID); err == nil {
		out.Groups = groupList(gr, acct.name, out.GID)
	} else if out.GID != out.UID {
		out.Groups = []uint32{out.GID}
	}
	return out, nil
}

type passwdEntry struct {
	name string
	uid  uint32
	gid  uint32
}

// lookupAccount finds an entry by name, or by uid when name is empty.
func lookupAccount(file, name string, uid uint32) (passwdEntry, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		if name != "" {
			return passwdEntry{}, fmt.Errorf("user %q: the image has no /etc/passwd (%v)", name, err)
		}
		return passwdEntry{}, fmt.Errorf("/etc/passwd: %v", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) < 4 {
			continue
		}
		id, err := strconv.ParseUint(f[2], 10, 32)
		if err != nil {
			continue
		}
		gid, err := strconv.ParseUint(f[3], 10, 32)
		if err != nil {
			continue
		}
		if (name != "" && f[0] == name) || (name == "" && uint32(id) == uid) {
			return passwdEntry{name: f[0], uid: uint32(id), gid: uint32(gid)}, nil
		}
	}
	if name != "" {
		return passwdEntry{}, fmt.Errorf("user %q is not in the image's /etc/passwd; use the numeric id (\"1000:1000\") or create the account in the image", name)
	}
	return passwdEntry{}, fmt.Errorf("uid %d is not in the image's /etc/passwd", uid)
}

func lookupGroup(file, name string) (uint32, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, fmt.Errorf("group %q: the image has no /etc/group (%v)", name, err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) < 3 || f[0] != name {
			continue
		}
		gid, err := strconv.ParseUint(f[2], 10, 32)
		if err != nil {
			break
		}
		return uint32(gid), nil
	}
	return 0, fmt.Errorf("group %q is not in the image's /etc/group; use the numeric id", name)
}

// groupList collects every group the account belongs to, primary first.
func groupList(file, user string, primary uint32) []uint32 {
	out := []uint32{primary}
	b, err := os.ReadFile(file)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) < 4 {
			continue
		}
		gid, err := strconv.ParseUint(f[2], 10, 32)
		if err != nil || uint32(gid) == primary {
			continue
		}
		for _, member := range strings.Split(f[3], ",") {
			if member == user {
				out = append(out, uint32(gid))
				break
			}
		}
	}
	return out
}

// setgroupsPath is where the kernel records whether this user namespace may
// change its supplementary groups; a unit test points it at a fixture.
var setgroupsPath = "/proc/self/setgroups"

// setgroupsAllowed reports whether setgroups(2) works in this namespace. A
// root host writes the whole map, so the kernel says "allow"; an unprivileged
// single mapping says "deny", and old kernels have no such file at all.
func setgroupsAllowed(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(b)) == "allow"
}

// clearSupplementaryGroups drops what a box would otherwise inherit from the
// process that started it. Measured 07.12.2026: without this, a box's root kept
// the host's groups (disk, wheel, video) and could read a file 1001:disk 0640.
func clearSupplementaryGroups() error {
	if !setgroupsAllowed(setgroupsPath) {
		return nil
	}
	return unixSetgroups(nil)
}

// keepIDAttr starts the program in a second user namespace inside the box: the
// box's init keeps id 0 and the capabilities the mounts need, the program gets
// the id it was told to run as, and both land on the caller's one host id.
//
// The obvious shape - map that id onto the caller in the OUTER namespace - does
// not work: a mapping without id 0 loses its capabilities at the re-exec, and
// then the box cannot mount at all ("make mounts private: operation not
// permitted", measured 07.12.2026).
func keepIDAttr(u userIDs) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: int(u.UID), HostID: 0, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: int(u.GID), HostID: 0, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
}

// applyUser drops the privileges of the calling process. The order matters:
// groups first, then the group id, then the user id - afterwards nothing can be
// raised again.
func applyUser(u userIDs) error {
	// The kernel denies setgroups when the mapping was written unprivileged, and
	// then the group list is already the caller's own - calling it would fail
	// the start for a box that is otherwise fine.
	if setgroupsAllowed(setgroupsPath) {
		if err := unixSetgroups(u.Groups); err != nil {
			return fmt.Errorf("setgroups: %w", err)
		}
	}
	if err := unixSetgid(int(u.GID)); err != nil {
		return fmt.Errorf("setgid %d: %w", u.GID, err)
	}
	if err := unixSetuid(int(u.UID)); err != nil {
		return fmt.Errorf("setuid %d: %w", u.UID, err)
	}
	return nil
}
