//go:build linux

package narwal

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A box may do what its program needs and nothing that touches the kernel
// underneath it. The list is deliberately short: the calls that load kernel
// code, debug another process, reboot, swap, or rearrange namespaces are the
// ones an escape uses, and every one of them is answered with EPERM so a
// program that merely probes one keeps running (the pattern kern ships, see
// docs/kern-rueckschluss.md).
//
// The filter is installed in the box's init before the program starts and is
// inherited by everything the program forks; `narwal exec` installs the same one
// before it starts its command. `--seccomp=off` turns it off for an image that
// really needs one of the calls, and the README says so.
func deniedSyscalls() []uint32 {
	return []uint32{
		unix.SYS_KEXEC_LOAD,        // load a kernel image
		unix.SYS_KEXEC_FILE_LOAD,   //
		unix.SYS_INIT_MODULE,       // load a kernel module
		unix.SYS_FINIT_MODULE,      //
		unix.SYS_DELETE_MODULE,     //
		unix.SYS_PTRACE,            // read or steer another process
		unix.SYS_REBOOT,            //
		unix.SYS_SWAPON,            //
		unix.SYS_SWAPOFF,           //
		unix.SYS_BPF,               // load eBPF programs
		unix.SYS_MOUNT,             // the mounts are the init's business
		unix.SYS_UMOUNT2,           //
		unix.SYS_PIVOT_ROOT,        //
		unix.SYS_SETNS,             // namespace hopping
		unix.SYS_UNSHARE,           //
		unix.SYS_OPEN_BY_HANDLE_AT, // reach a file the box cannot name
		unix.SYS_PERF_EVENT_OPEN,   // side-channel sampling
		unix.SYS_USERFAULTFD,       // memory games on the kernel's side
		unix.SYS_ACCT,              // process accounting
	}
}

// seccomp constants: the audit token names the ABI the numbers belong to, so a
// filter written for x86_64 cannot be satisfied by arm64 numbering.
const (
	auditArchX86_64  = 0xC000003E
	auditArchAArch64 = 0xC00000B7

	seccompRetKillProcess = 0x80000000
	seccompRetAllow       = 0x7FFF0000
	seccompRetErrno       = 0x00050000

	bpfLdAbs = 0x20 // BPF_LD | BPF_W | BPF_ABS
	bpfJeq   = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	bpfRet   = 0x06 // BPF_RET | BPF_K
)

// seccompFilter is the program for one ABI: check the arch, then every denied
// number, then allow. A different ABI is killed rather than allowed, which is
// how the x32 aliasing trick (a foreign number space on the same arch) is shut.
func seccompFilter(arch uint32, denied []uint32) []unix.SockFilter {
	f := make([]unix.SockFilter, 0, len(denied)+4)
	f = append(f, unix.SockFilter{Code: bpfLdAbs, K: 4}) // seccomp_data.arch
	f = append(f,
		unix.SockFilter{Code: bpfJeq, Jt: 1, Jf: 0, K: arch},    // skip the kill
		unix.SockFilter{Code: bpfRet, K: seccompRetKillProcess}, // foreign ABI
		unix.SockFilter{Code: bpfLdAbs, K: 0},                   // seccomp_data.nr
	)
	for _, nr := range denied {
		f = append(f, unix.SockFilter{Code: bpfJeq, Jt: 0, Jf: 1, K: nr}) // denied -> next
		f = append(f, unix.SockFilter{Code: bpfRet, K: seccompRetErrno | uint32(unix.EPERM)})
	}
	return append(f, unix.SockFilter{Code: bpfRet, K: seccompRetAllow})
}

// currentAuditArch is the ABI this binary runs on. Anything else in a box's
// syscall is not going to be a request this program made.
func currentAuditArch() uint32 {
	switch runtime.GOARCH {
	case "arm64":
		return auditArchAArch64
	default:
		return auditArchX86_64
	}
}

// installSeccomp puts the filter on this process (and so on everything it
// starts). No no-new-privs is set: the box's own setuid helpers keep working,
// and the capability the call needs is one the box already holds.
func installSeccomp() error {
	prog := seccompFilter(currentAuditArch(), deniedSyscalls())
	filter := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	if _, _, errno := unix.Syscall(unix.SYS_SECCOMP, seccompSetModeFilter, 0,
		uintptr(unsafe.Pointer(&filter))); errno != 0 {
		return fmt.Errorf("seccomp: %v", errno)
	}
	return nil
}

// seccompSetModeFilter is SECCOMP_SET_MODE_FILTER, which x/sys does not name.
const seccompSetModeFilter = 1
