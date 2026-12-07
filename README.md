# narwal

OCI images as short-lived boxes, in one static Go binary: pull an image, run it
as a box, look into it, tear it down. Compose files with services, dependencies
and health checks included. No daemon, no docker socket, no host install.

    go build -o bin/narwal ./cmd/narwal
    go install github.com/gurucoyote/narwal/cmd/narwal@latest

    narwal pull alpine
    narwal run -d --name web --net none alpine sleep 300
    narwal exec web sh -c 'hostname; ls /'
    narwal compose up -d
    narwal compose ps --format=json
    narwal version

`narwal version` prints `narwal v0.1.0` for a release build and `narwal dev` for
a working copy; the scheme and the build flag are in docs/design/release.md.

The command is also embedded in the [akmesh](https://github.com/gurucoyote/akmesh)
binary as `akmesh narwal`; there it runs under akmesh's Landlock policy. This
repository is the source of that code: akmesh requires this module instead of
carrying a copy.

## Windows

Boxes are Linux namespaces, so on Windows they run inside a WSL distribution, and
this binary can make that distribution itself:

    scripts/make-narwal-distro.sh --embed
    CGO_ENABLED=0 GOOS=windows go build -tags narwal_distro -o narwal.exe ./cmd/narwal

    narwal.exe wsl-init          # imports the rootfs the binary carries
    narwal.exe wsl-list
    narwal.exe run --rm alpine echo hi
    narwal.exe wsl-mount D:      # mounts a drive WSL left out (stick, SD card)
    narwal.exe wsl-delete --yes

The rootfs holds `/bin/narwal` and the few files WSL needs: no shell, no busybox.
WSL starts the program with `--exec`, so a shell is never in the way
(docs/measurements.md, "eine Distro ohne Shell"). What this costs: `wsl -d narwal`
without a command has no shell to talk to - use `wsl -d narwal --exec /bin/narwal`.
Without the build tag the binary carries no rootfs and `wsl-init` asks for `--tar`.

An embedder can hand the call to its own distribution by setting
`narwal.SetForward`; akmesh does exactly that, with its own image. Without a route
the Windows build says so instead of pretending.

## Privileges

As root, a box's root is the host's root. As a normal user, narwal maps exactly
one id: container root is the caller. Docker rootless maps uid 0 to the caller
as well, but adds the 65,536 subordinate ids from /etc/subuid on top; narwal
maps no range. What that means in practice:

- a file the box writes into a bind mount (`-v`) belongs to the caller on the
  host, and the caller's files appear as root inside
- the box's root can write only where the caller can; a root-owned 0755
  directory is `Permission denied` inside
- every other id - in the image, in a mount, `-u 1000` - surfaces as 65534
  (nobody); `-u/--user` with a non-root id is refused for a normal user,
  because one id is all the namespace has

No /etc/subuid, newuidmap or newgidmap is involved; unprivileged user namespaces
have to be enabled on the host.

## Tests

    go test ./...

These are unit tests: they need neither root nor an image. Runs that start real
boxes need both (`$NARWAL_ROOT`, by default `$HOME/.cache/narwal`) and are
recorded in `docs/measurements.md`.

## Licence

BSD 3-Clause; see LICENSE. What this binary links is recorded in NOTICE, with
licence and copyright line per module. The u-root and gobusybox notices belong
to the akmesh build that embeds this code, not to this binary.
