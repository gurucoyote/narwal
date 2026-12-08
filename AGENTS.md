# Agents Guide for narwal

OCI images as short-lived boxes in one Go binary: pull, run, ps, exec, compose.
No daemon, no containerd, no docker socket - namespaces, overlayfs and netlink
from the standard library plus `golang.org/x/sys` and `vishvananda/netlink`.
Code, comments, identifiers and commit messages are English; documents meant
for Martin are German.

## Where it lives

This repository is the source of the command. The akmesh binary embeds the same
package as `akmesh narwal` through its own `cmd/narwal`, and there the call runs
under akmesh's Landlock policy. Nothing is copied: akmesh requires this module
and replaces it with the local path, the same way it does with kuhl.

The rule that follows from that: a change here must not depend on akmesh
internals. Windows is the one place where an embedder has something this module
cannot have - a route into a Linux distribution. The module does not carry that
route; it asks for it: `narwal.SetForward` installs the embedder's route once,
and without one the Windows build refuses the call honestly. akmesh installs its
wsl.exe route from its own `cmd/narwal/wire_windows.go`.

## Layout

- `internal/narwal/`: the command. `narwal.go` is the dispatcher and the help
  text, `compose*.go` the compose front end, `net*.go` the network setup,
  `exec.go` the way into a running box, `store.go`/`pull.go`/`run.go` the store
  and the box lifecycle.
- `cmd/narwal/`: the standalone binary. It refuses a set AKMESH_POLICY instead
  of running unconfined.
- `internal/wsl`, `internal/wslcmd`, `internal/wslconf`, `internal/wslrun`: the
  Windows side. `wsl-init`, `wsl-list`, `wsl-default`, `wsl-delete` and `wslconf`
  manage the WSL distribution the boxes run in; every other command on Windows is
  handed to `/bin/narwal` inside that distribution.
- `internal/mount`, `cmd/mount`: the mount the WSL rootfs ships, so /mnt/c
  exists inside the distribution and Windows paths work without copying. Taken
  from akmesh; WSL's /init calls /bin/mount for drvfs.
- `scripts/make-narwal-distro.sh`: builds the rootfs tar a Windows binary carries
  (static Linux binary, mount, passwd, group, CA bundle, empty directories - no
  shell).
  `--embed` puts it in `cmd/narwal/distro/`, where the `narwal_distro` build tag
  expects it; the tar itself is build output and never tracked.
- `docs/`: the design notes and the measurements that belong to narwal alone.

## Build, test, prove

    go build -o bin/narwal ./cmd/narwal
    go test ./...

Ein Release baut `.github/workflows/release.yaml` bei einem Tag `v*`; dieselben
Schritte von Hand:

    ./scripts/package-release.sh v0.1.0 linux/amd64 /tmp/dist

`go test ./...` runs unit tests only: no root, no image, and that is what CI runs
as an ordinary user. A build is not a proof; a change is done when a test or a
documented run exercised it, not when it compiles. Runs that start real boxes
need root and an `alpine` image in the store, and they are recorded in
`docs/measurements.md` with the command that produced them.

## Rules that outrank convenience

- Fail closed. A broken policy or a missing namespace exits nonzero; it never
  falls back to running unconfined.
- Say what is not done. An unsupported compose field or flag is refused with a
  reason, not ignored in silence.
- Follow the tool the agent already knows. Flag spellings and output shapes
  follow docker, not a cleaner invention of ours.
- Numbers are human readable and name the command that produced them.

## Git

Public on GitHub as `github.com/gurucoyote/narwal`; that is the module path and
the name `go install` resolves. One topic per commit, imperative one-line
message. Build artefacts (`bin/`, `*.test`) are never tracked, and neither are
local measurements of someone's machine.

## Landing the Plane (Session Completion)

**When ending a work session**, complete the steps below. Work is complete when
the tests and builds pass, the tickets are filed and the tree is clean.

1. **File issues for remaining work** - Anything that needs follow-up gets an issue
2. **Run quality gates** (if code changed) - Tests, linters, builds
3. **Update issue status** - Close finished work, update in-progress items
4. **Commit** - One topic per commit, imperative one-line message
5. **Verify** - `git status` ends clean, nothing left uncommitted
6. **Hand off** - Provide context for the next session

**A push needs the push word.** Commits land locally as the work goes and stay
there. Origin moves only when Martin's message names pushing - "push", "push
das", "nach origin", "hochladen". His "go ahead", "weiter" or "mach weiter"
approve the work and start the next step; the commits stay local. The wait is
the point: a push starts CI, so CI checks one whole section instead of every
commit. Until the push word comes, the hand-off names the unpushed commits as
such. When it comes:

```bash
git pull --rebase
bd sync
git push
git status  # MUST show "up to date with origin"
```
