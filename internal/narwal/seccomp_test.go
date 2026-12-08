//go:build linux

package narwal

import (
	"testing"

	"golang.org/x/sys/unix"
)

// The program has to ask about the ABI first (a filter written for one arch
// must not be satisfied by another's numbering), then about every denied call,
// and it has to end with a plain allow.
func TestSeccompFilterShape(t *testing.T) {
	prog := seccompFilter(auditArchX86_64, []uint32{42, 7})
	if len(prog) != 4+2*2+1 {
		t.Fatalf("program has %d instructions, want %d", len(prog), 4+2*2+1)
	}
	if prog[0].Code != bpfLdAbs || prog[0].K != 4 {
		t.Errorf("first instruction must load the arch, got %+v", prog[0])
	}
	if prog[1].Code != bpfJeq || prog[1].K != auditArchX86_64 || prog[1].Jt != 1 {
		t.Errorf("second instruction must compare the arch and skip the kill, got %+v", prog[1])
	}
	if prog[2].Code != bpfRet || prog[2].K != seccompRetKillProcess {
		t.Errorf("a foreign ABI must be killed, got %+v", prog[2])
	}
	if prog[3].Code != bpfLdAbs || prog[3].K != 0 {
		t.Errorf("then the syscall number is loaded, got %+v", prog[3])
	}
	last := prog[len(prog)-1]
	if last.Code != bpfRet || last.K != seccompRetAllow {
		t.Errorf("the program must end with allow, got %+v", last)
	}
	// Each denied number is followed by its EPERM answer.
	for i := 4; i < len(prog)-1; i += 2 {
		if prog[i].Code != bpfJeq {
			t.Errorf("instruction %d should compare a number: %+v", i, prog[i])
		}
		if prog[i+1].K != seccompRetErrno|uint32(unix.EPERM) {
			t.Errorf("instruction %d should answer EPERM: %+v", i+1, prog[i+1])
		}
	}
}

// The list is the promise: these are the calls a box may not make. A new
// image that needs one of them takes --seccomp=off, and the README says so.
func TestDeniedSyscallsNamesTheEscapes(t *testing.T) {
	denied := deniedSyscalls()
	want := map[uint32]string{
		unix.SYS_PTRACE:            "ptrace",
		unix.SYS_INIT_MODULE:       "init_module",
		unix.SYS_MOUNT:             "mount",
		unix.SYS_UNSHARE:           "unshare",
		unix.SYS_KEXEC_LOAD:        "kexec_load",
		unix.SYS_BPF:               "bpf",
		unix.SYS_SETNS:             "setns",
		unix.SYS_REBOOT:            "reboot",
		unix.SYS_SWAPON:            "swapon",
		unix.SYS_PIVOT_ROOT:        "pivot_root",
		unix.SYS_OPEN_BY_HANDLE_AT: "open_by_handle_at",
	}
	have := map[uint32]bool{}
	for _, nr := range denied {
		have[nr] = true
	}
	for nr, name := range want {
		if !have[nr] {
			t.Errorf("%s (%d) is not denied", name, nr)
		}
	}
	if len(denied) != len(have) {
		t.Errorf("the deny list repeats a number: %v", denied)
	}
}
