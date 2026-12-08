//go:build linux

package narwal

import (
	"errors"
	"testing"
)

// The whole point of narwal-bv0: without root, an image that names its own user
// ran into a refusal. keep-id is what makes that box run, so it is the default.
func TestUsernsForTakesKeepIDForAForeignID(t *testing.T) {
	mode, auto := usernsFor("", userIDs{UID: 101, GID: 101}, 1000, nil)
	if mode != "keep-id" || !auto {
		t.Errorf("usernsFor = %q, %v; want keep-id, true", mode, auto)
	}
}

// The caller's word wins, including the strict one that keeps the refusal.
func TestUsernsForLeavesTheCallersWordAlone(t *testing.T) {
	for _, want := range []string{"keep-id", "fail"} {
		mode, auto := usernsFor(want, userIDs{UID: 101, GID: 101}, 1000, nil)
		if mode != want || auto {
			t.Errorf("usernsFor(%q) = %q, %v; want the value back, false", want, mode, auto)
		}
	}
}

// With root on the host every id is mapped already; nothing to decide.
func TestUsernsForIsSilentForRoot(t *testing.T) {
	if mode, auto := usernsFor("", userIDs{UID: 101, GID: 101}, 0, nil); mode != "" || auto {
		t.Errorf("usernsFor as root = %q, %v; want \"\", false", mode, auto)
	}
}

// A box that stays root needs no keep-id either - that is the ordinary case.
func TestUsernsForIsSilentForRootIDs(t *testing.T) {
	if mode, auto := usernsFor("", userIDs{}, 1000, nil); mode != "" || auto {
		t.Errorf("usernsFor for uid 0 = %q, %v; want \"\", false", mode, auto)
	}
}

// An unresolvable user is the child's error to report; guessing a mode here
// would only bury it.
func TestUsernsForIsSilentOnAResolveError(t *testing.T) {
	if mode, auto := usernsFor("", userIDs{UID: 101}, 1000, errors.New("no such user")); mode != "" || auto {
		t.Errorf("usernsFor with error = %q, %v; want \"\", false", mode, auto)
	}
}
