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

A release is a tag: the [releases page](https://github.com/gurucoyote/narwal/releases)
carries one archive per target - linux/amd64, linux/arm64, and windows/amd64
with the WSL rootfs inside - plus SHA256SUMS and its signature SHA256SUMS.sig.
Check both, the second against docs/release-allowed-signers:

    sha256sum -c SHA256SUMS
    ssh-keygen -Y verify -f docs/release-allowed-signers \
      -I narwal-release -n narwal -s SHA256SUMS.sig < SHA256SUMS

macOS is not published; nothing here has ever started a box on it. What each
archive holds and what the CI checks before it publishes is in
docs/design/release.md.

## Where the idea comes from

Two projects showed that this shape is worth having: [kiri](https://github.com/libracoder/kiri)
and [kern](https://github.com/getkern/kern). Both are Rust, both have no daemon,
both speak Docker's formats, and both are far ahead of narwal in what they can
do. narwal takes the idea, not the code - no line is shared, and NOTICE lists
everything that is linked.

What differs, and stays different: Go instead of Rust, no macOS build, no
allowlist of syscalls (the deny list is short and narwal's own), and one id per
box instead of subuids. What both have solved and narwal still has open is
written down, with dates and versions, in docs/inspirationen.md.

## What the command does

- images and the store: `pull`, `images`, `save`, `load`, `tag`, `rmi`; a tag is
  a name, not a copy, and the store lives under `$NARWAL_ROOT`
- boxes: `run`, `ps`, `logs`, `stop`, `rm`, `start`, `restart`, `exec`, `cp`;
  a box is a process tree plus a directory holding its spec and its log
- `build` from a Dockerfile: steps, cache, multi-stage, `.dockerignore`
- networks: `network ls|create|rm`, `net-init`, `net-down`, and `--net
  none|host|boxnet|pasta` with `-p HOST:BOX`
- `compose`: `config`, `up -d`, `down`, `ps`, `logs`, `exec`
- `cache ls|prune`, `inspect`, `version`

## Compose

`compose.yaml` is read strictly: an unknown key is refused with its line number
instead of being dropped. What a service can say: `image`/`build`, `command`,
`entrypoint`, `environment` (map or list), `working_dir`, `hostname`, `user`,
`container_name`, `ports` as `HOST:BOX` and tcp only, `volumes` as bind mounts
`source:target`, one network per service, `depends_on` with `service_started` or
`service_healthy`, `healthcheck`, `restart`, `profiles`.

Refused with a reason: `deploy`, `include`, `depends_on:
service_completed_successfully`, udp ports, a port without a host port. The
full table, and what is read but cannot take effect, is in
docs/design/narwal-compose-support.md.

## The Docker API

An agent's tooling speaks docker, so narwal answers in it - for the part narwal
can do. `narwal api` serves the Docker Engine API on a socket; it is a command,
not a service, so the socket exists while it runs and nothing else:

    narwal api &                      # unix://$XDG_RUNTIME_DIR/narwal/docker.sock
    export DOCKER_HOST=unix://$XDG_RUNTIME_DIR/narwal/docker.sock
    docker ps
    docker logs NAME

Served: `/_ping`, `/version`, `/info`, `/images/json`, `/images/create`,
`/images/{name}/json`, `/containers/json`, `/containers/create`,
`/containers/{id}/json|start|wait|kill|stop|logs|attach|archive|exec`,
`/exec/{id}/start|json`, `/networks` and `/networks/{id}`,
`DELETE /containers/{id}` and `/events` - the handshake, the images, a box's
whole life from created to removed, including its exit code, the files an
archive carries in and out, commands run inside it, and its network. Working
with the official Go SDK is
measured, not assumed: `Ping`, `ServerVersion`, `ImageList`, `ImagePull`,
`ContainerCreate`, `ContainerStart`, `ContainerWait` (exit code), `ContainerLogs`,
`ContainerList`, `ContainerInspect`, `ContainerStop`, `ContainerRemove`,
`ContainerExec`, `CopyToContainer`/`CopyFromContainer` and `ContainerAttach`
all answer - and so does the docker CLI itself: `docker run`, `run -d`, `ps`,
`logs`, `exec`, `cp`, `kill`, `wait`, `rm`, `port`, `inspect`, `network ls` and
`network inspect` were measured against `DOCKER_HOST=unix://...`
(docs/measurements.md).

A box on the bridge is a box like the CLI's `--net boxnet`: `docker run -d -p
8080:80` puts it on the network `narwal net-init` made and forwards the port, so
the service answers on the host - and a second box reaches it at its address.
Ports are tcp, `HOST:BOX`, no random host port and no bind to a single host
address, because narwal's own `-p` is that too. Through the API an empty host
port is docker's "pick one", and narwal records the number it picked.

A tool that knows this API runs on it: testcontainers-go starts a container,
waits for its port, runs a command, copies a file in and out, reads the logs and
terminates it - its reaper included, without `TESTCONTAINERS_RYUK_DISABLED`.
Measured with v0.34.0 (reaper 0.10.2) and v0.45.0 (reaper 0.14.0) on 08.12.2026,
eight steps green both times (docs/measurements.md).

Everything else is refused with docker's error shape and a reason naming what
narwal serves, never answered half-filled: no `build`, no swarm, no volumes, no
`network create` (a network is a bridge with a subnet and needs root, so it is
made once with `narwal net-init`), and no port publishing by UDP.
A create that asks for a memory limit, a TTY, a device or a privileged box is
refused the same way, because a field narwal would ignore is a lie about the
box.
Three limits worth knowing: the log stream is stdout-only frames, because a box
writes both streams into one file; a box has no stdin to attach, so `attach`
with stdin is refused by name instead of swallowing input; and `network default`
gets a box without a network unless it names a port.

Boxes carry labels, the way docker tools find and clean up what they made:
`run -l KEY=VALUE`, `labels:` in a compose service, and `ps --filter
label=KEY[=VALUE]`. A compose box gets `com.docker.compose.project` and
`com.docker.compose.service` beside its own.

## What it does not do

- no daemon, no Docker API service; nothing keeps running in the background to
  watch a box, which is why `restart: always` applies at start and at the next
  `up`, not continuously. The API is `narwal api`, a command whose socket exists
  only while it runs
- no cgroups: memory, CPU and pid limits are not applied, and the compose file
  says so instead of pretending
- the seccomp deny list is short and belongs to narwal, not to Docker: kernel
  module loading, ptrace, mount/umount/pivot_root, setns/unshare, reboot, swap,
  bpf, perf_event_open, userfaultfd, acct and open_by_handle_at answer EPERM.
  A program that needs one of them takes `--seccomp=off`, and then the box runs
  with the kernel's rules only
- no named volumes, no tmpfs, no devices or GPU, no `privileged`, no capability
  tuning, no more than one network per service, no swarm
- no Windows boxes: the namespaces are Linux, on Windows they run inside a WSL
  distribution (see above)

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

`--userns keep-id` lifts the last point for a single id: the program runs as the
user you name (`-u 1212`, or the image's `USER`), and that id is mapped onto the
caller. The box around it keeps id 0 and the capabilities the mounts need, the
program gets its own namespace one level deeper. Inside, `id` says 1212 and the
files it writes in a bind mount belong to you; outside, nobody sees a 1212.
Without root, narwal takes keep-id by itself as soon as the image's `USER` or
`-u` names an id other than 0, and says so on stderr; `--userns=fail` keeps the
old refusal for scripts that would rather stop than guess.
What it does not give you:

- no second id: supplementary groups of the account are dropped, and an image
  that starts as root and then switches to its own user (the plain nginx image)
  cannot run this way - use the unprivileged variant (nginx-unprivileged, 8080)
- no root inside the program's namespace, so it cannot mount, bind low ports or
  chown files to another id
- it is not a drop of privilege inside the box: the box's root and the program
  are the same host id, so everything the image owns as root appears as the
  program's own and stays writable (measured: with `-u 101`, /etc/passwd shows
  as 101:101 and /etc is writable). What keep-id changes is the id `id` prints
  and whom the files belong to, not how much the box itself may do.
- `narwal exec` runs as the program's id, the way docker does it, and
  `exec -u root` enters as the box's root for the package install that needs it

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
