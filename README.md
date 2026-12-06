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

The command is also embedded in the [akmesh](https://github.com/gurucoyote/akmesh)
binary as `akmesh narwal`; there it runs under akmesh's Landlock policy. This
repository is the source of that code: akmesh requires this module instead of
carrying a copy.

Boxes are Linux namespaces; on Windows they run inside a WSL distribution, and
`narwal wsl-init`, `wsl-list`, `wsl-default` and `wsl-delete` manage it. An embedder can hand
the call to a Linux distribution by setting `narwal.SetForward` (akmesh does
exactly that); without a route the Windows build says so instead of pretending.

## Tests

    go test ./...

These are unit tests: they need neither root nor an image. Runs that start real
boxes need both (`$NARWAL_ROOT`, by default `$HOME/.cache/narwal`) and are
recorded in `docs/measurements.md`.

## Licence

BSD 3-Clause; see LICENSE. What this binary links is recorded in NOTICE, with
licence and copyright line per module. The u-root and gobusybox notices belong
to the akmesh build that embeds this code, not to this binary.
