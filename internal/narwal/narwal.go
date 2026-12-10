//go:build linux

// Package narwal runs OCI images as short-lived boxes: pull an image from a
// registry, start it in its own namespaces, stop it.
//
// No daemon, no socket, no shared database. A box is a process tree plus a
// directory that holds its specification and its log; when the process tree is
// gone the box is gone.
//
// Scope, deliberately: images, bind mounts, network none, host or a boxnet
// bridge, several boxes at once, and compose files in compose.go. No Docker
// API, no build daemon.
package narwal

import (
	"fmt"
	"os"
	"strings"

	"github.com/gurucoyote/narwal/internal/version"
)

// usage is the help text. It names the flags the code really reads.
const usage = `Usage: narwal COMMAND

Run OCI images as short-lived boxes, without a daemon.

Commands:
  pull IMAGE           fetch an image and unpack it into the store
  images               list unpacked images
  load [-i DATEI]      import an image archive (docker save or OCI), also from stdin
  save IMAGE [-o DATEI] write the image as an archive docker load can read
  tag SOURCE TARGET     give an image in the store a second name
  inspect NAME|IMAGE    print one object as JSON, like docker inspect
  start NAME            start a stopped box again from its spec
  restart NAME          stop a running box and start it again
  run [flags] IMAGE [ARGS...]
                       start a box from an image
  build [-t NAME] [-f DOCKERFILE] [--net MODE] [--build-arg K=V] [CONTEXT]
                       build an image from a Dockerfile; RUN steps are cached
                       unless --no-cache is given (--no-cache runs every step
                       and stores nothing)
  ps [--all] [--filter label=K[=V]]
                       list running boxes (--all: stopped ones too)
  api [--listen unix://PATH]
                       serve the Docker Engine API on a socket, so an agent's
                       docker tooling talks to narwal (default
                       $XDG_RUNTIME_DIR/narwal/docker.sock, as root
                       /run/narwal/docker.sock); no port, no daemon
  cp SRC DST           copy between the host and a box or an image
  exec [-i] [-e K=V] NAME CMD [ARGS...]
                       run a command inside a running box
  network ls           list networks (--format json: one object per line)
  network create NAME [--subnet CIDR]
                       create a network (a free 10.x.0.0/16 unless --subnet is
                       given; as root the bridge is built at once)
  network rm NAME      remove a network, refuses while boxes are on it
  net-init [--net NAME] [--subnet CIDR] [--egress]
                       one-time root step: create the bridge, separate it from
                       the other narwal networks (--egress: also forwarding and
                       one masquerade rule, so boxes can reach outside)
  net-down [--net NAME]
                       remove the bridge
  compose [-f FILE] config | up [-d] [--no-build] | down
          | ps [--format=json] | logs [SERVICE...] | exec SERVICE CMD [ARGS...]
                       read compose.yaml, start its services on their project
                       network (with DROP rules between networks, like docker)
                       and remove them again
  cache ls | prune [MiB]
                       show or prune the build cache
  rmi IMAGE            remove an image from the store
  attach NAME          put your terminal on a running box's terminal
                       (with Ctrl-P Ctrl-Q you let go, the box keeps running)
  logs NAME            print a box's output
  stop NAME            stop a box
  rm NAME              stop and forget a box
  version              print the version

Windows (WSL):
  wsl-init [--name NAME] [--dir DIR] [--tar FILE] [--user NAME]
           [--hostname NAME] [--version 2]
                       import a rootfs tar as a WSL distribution, default
                       narwal-wsl.tar next to the program
  wsl-list            list the distributions wsl.exe knows
  wsl-default [NAME]  make a distribution the default one
  wsl-delete [--name NAME] [--yes]
                       unregister a distribution; its directory stays
  wslconf [--path FILE] [--user NAME] [--hostname NAME] [--systemd]
          [--no-interop] [--no-automount]
                       write /etc/wsl.conf inside a running distribution
  wsl-mount [DRIVE ...] mount the Windows drives WSL left out (a USB stick,
                       an SD card); without arguments A: to Z: are tried

Flags of run:
  --name NAME          name the box (default: generated)
  -d, --detach         start and return instead of waiting
  -t, --tty            give the program a terminal; in the foreground it needs
                       a terminal on stdin, with -d attach reaches it later
  -i, --interactive    keep the program's stdin open after a detached start, so
                       "narwal attach" can type into it (docker's OpenStdin)
  --rm                 remove the box when it exits
  -v SRC:DST[:ro]      bind mount SRC from the host at DST in the box (repeatable)
  -e KEY=VALUE         set an environment variable (repeatable)
  -w DIR               working directory inside the box
  -p HOST:BOX[:tcp]    publish a port of the box on the host (--net boxnet or pasta)
  --network NAME       box network to join (default narwal0, only with --net boxnet)
  --net none|host|boxnet|pasta
                       none: own namespace, loopback only (default)
                       host: share the host's network (full access)
                       boxnet: bridge network, boxes reach each other by name
                       (needs root; -p publishes a port)
                       pasta: userland network, no host rule needed; the box gets
                       10.0.2.15, the host is 10.0.2.2; -p publishes a port
  --hostname NAME      host name inside the box
  -u, --user USER      run as this user: "1000", "1000:1000" or a name from the
                       image's /etc/passwd (default: the image's USER)
  --userns keep-id|fail
                       keep-id: without root, run the program as the user above
                       although the host user can map only one id; the id lands
                       on you, so the box needs no root inside (supplementary
                       groups and ids other than that one are not available).
                       keep-id is the default when the image's USER or -u names
                       an id other than 0; fail refuses such a box instead.
  --seccomp deny|off   deny (default): the box may not load kernel modules,
                       trace processes, mount, reboot, swap or change
                       namespaces; those calls answer EPERM. off: no filter.
                       A box that needs one of them takes off and says so.
  --rootfs DIR         run DIR as the root filesystem instead of an image
  --shell              start /bin/sh instead of the image's command
  --health-cmd CMD     run CMD inside the box every interval to decide health;
                       the word goes through /bin/sh, a JSON array ("[\"a\"]")
                       runs directly (default: the image's HEALTHCHECK)
  --health-interval D  how often the check runs (default 30s)
  --health-timeout D   how long one check may take, then it is killed (30s)
  --health-retries N   failed checks in a row before unhealthy (default 3)
  --health-start-period D
                       time the box needs to boot; failing checks keep the
                       status starting for this long (default 0s)
  --health-start-interval D
                       interval during the start period (default: interval)
  --no-healthcheck     run no check, even when the image declares one

Flags of ps, images and version:
  --format json        print Docker's JSON: one object per line

Flags of cp:
  BOX:/path            a path inside a box, or inside an image that is in the store
  -                    a tar stream on stdout (source) or stdin (destination)

Environment:
  NARWAL_ROOT          store directory (default: $HOME/.cache/narwal)
`

func versionString() string {
	return version.Line("narwal")
}

// commandHelp is what "narwal CMD --help" prints: one line per command, in the
// same words the main help uses.
var commandHelp = map[string]string{
	"pull":    "usage: narwal pull IMAGE",
	"images":  "usage: narwal images [--format json]",
	"load":    "usage: narwal load [-i FILE]",
	"save":    "usage: narwal save IMAGE [-o FILE]",
	"tag":     "usage: narwal tag SOURCE TARGET",
	"inspect": "usage: narwal inspect NAME|IMAGE",
	"start":   "usage: narwal start NAME",
	"restart": "usage: narwal restart NAME",
	"run":     "usage: narwal run [flags] IMAGE [ARGS...]  (narwal --help lists the flags)",
	"build":   "usage: narwal build [-t NAME] [-f DOCKERFILE] [--net MODE] [--build-arg K=V] [CONTEXT]",
	"ps":      "usage: narwal ps [--all] [--format json] [--filter label=K[=V]]",
	"api": "usage: narwal api [--listen unix://PATH]\n" +
		"  serves /_ping, /version, /info, /images/json, /images/create,\n" +
		"  /images/{name}/json, /containers/json, /containers/{id}/json and\n" +
		"  /containers/{id}/logs; everything else is refused with a reason\n" +
		"  (docs/design/docker-api.md). One command, one socket, no daemon.",
	"cp":       "usage: narwal cp SRC DST",
	"exec":     "usage: narwal exec [-i] [-e K=V] [-u USER] NAME CMD [ARGS...]",
	"attach":   "usage: narwal attach NAME    (detach with Ctrl-P Ctrl-Q)",
	"logs":     "usage: narwal logs NAME",
	"stop":     "usage: narwal stop [-f] NAME...",
	"rm":       "usage: narwal rm [-f] [-v] NAME...",
	"rmi":      "usage: narwal rmi IMAGE",
	"version":  "usage: narwal version [--format json]",
	"cache":    "usage: narwal cache ls | prune [MiB]",
	"compose":  "usage: narwal compose [-f FILE] config | up [-d] [--no-build] | down | ps [--format=json] | logs [SERVICE...] | exec SERVICE CMD [ARGS...]",
	"network":  "usage: narwal network ls | create NAME [--subnet CIDR] | rm NAME",
	"net-init": "usage: narwal net-init [--net NAME] [--subnet CIDR] [--egress]",
	"net-down": "usage: narwal net-down [--net NAME]",
}

// wantsHelp is the one check every subcommand shares: -h or --help as the first
// argument prints that command's line and exits 0, the way docker does it.
func wantsHelp(args []string) bool {
	return len(args) > 0 && (args[0] == "-h" || args[0] == "--help")
}

// onlyWords refuses flags for a command that has none. The caller has already
// answered -h/--help, so anything else with a dash is a mistake, not a name.
func onlyWords(verb string, args []string, stderr *os.File) bool {
	for _, a := range args {
		if len(a) > 1 && strings.HasPrefix(a, "-") {
			fmt.Fprintf(stderr, "narwal %s: unknown flag %q (narwal %s --help)\n", verb, a, verb)
			return false
		}
	}
	return true
}

// embeddedIn reports whether this process was started in the embedded form,
// "akmesh narwal ...": akmesh hands narwal the command word in argv and calls
// Run with the rest, so the second word is the whole answer.
//
// The name of the file on disk says nothing about it, and guessing from that
// name turned a renamed release artefact into "unknown command narwal"
// (narwal-l90, measured 08.12.2026: /tmp/nb2/narwal-014 started a box, the box
// re-executed itself with a "narwal" in front, and the standalone dispatcher
// knew no such command).
func embeddedIn(argv []string) bool {
	return len(argv) > 1 && argv[1] == "narwal"
}

// selfArgs is the argument list for re-executing this binary with one of the
// internal commands: the embedded form needs the "narwal" word in front because
// akmesh's dispatcher strips it, the standalone form must not have it because
// narwal's own dispatcher does not.
func selfArgs(args ...string) []string {
	if embeddedIn(os.Args) {
		return append([]string{"narwal"}, args...)
	}
	return args
}

// Run is the entry point the akmesh binary reaches for "narwal".
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	sub, rest := args[0], args[1:]
	if wantsHelp(rest) {
		if h, ok := commandHelp[sub]; ok {
			fmt.Fprintln(stdout, h)
			return 0
		}
	}
	// The WSL commands manage the distribution itself; on Windows they run here
	// too, so the list lives in one place (wslcmd.go).
	if code, ok := runWSL(sub, rest, stdin, stdout, stderr); ok {
		return code
	}
	switch sub {
	case "pull":
		return runPull(rest, stdout, stderr)
	case "images":
		return runImages(rest, stdout, stderr)
	case "run":
		return runRun(rest, stdin, stdout, stderr)
	case "api":
		return runAPI(rest, stdout, stderr)
	case "ps":
		return runPS(rest, stdout, stderr)
	case "logs":
		return runLogs(rest, stdout, stderr)
	case "stop":
		return runStop(rest, stdout, stderr, false)
	case "rm":
		return runStop(rest, stdout, stderr, true)
	case "version":
		return runVersion(rest, stdout, stderr)
	case "tag":
		return runTag(rest, stdout, stderr)
	case "inspect":
		return runInspect(rest, stdout, stderr)
	case "start":
		return runStart(rest, stdout, stderr, false)
	case "restart":
		return runStart(rest, stdout, stderr, true)
	case "save":
		return runSave(rest, stdout, stderr)
	case "load":
		return runLoad(rest, stdin, stdout, stderr)
	case "cp":
		return runCP(rest, stdin, stdout, stderr)
	case "compose":
		return runCompose(args[1:], stdin, stdout, stderr)
	case "cache":
		return runCache(args[1:], stdout, stderr)
	case "rmi":
		return runRmi(args[1:], stdout, stderr)
	case "build":
		return runBuild(args[1:], stdin, stdout, stderr)
	case "attach":
		return runAttach(args[1:], stdin, stdout, stderr)
	case "exec":
		return runExec(rest, stdin, stdout, stderr)
	case "net-init":
		return runNetInit(rest, stdout, stderr)
	case "net-down":
		return runNetDown(rest, stdout, stderr)
	case "network":
		return runNetwork(rest, stdout, stderr)
	case "__exec":
		// Internal: the process that joins a box's namespaces.
		return initExec(rest, stderr)
	case "__init":
		// Internal: the child process that becomes the box's PID 1.
		return initBox(rest, stderr)
	case "__forward":
		// Internal: one process per published port, dies with the box.
		return runForward(rest, stderr)
	default:
		fmt.Fprintf(stderr, "narwal: unknown command %q\n\n%s", sub, usage)
		return 2
	}
}

// flagValue is the one-line "flag may be written --x=v or --x v" reader.
func flagValue(args []string, i *int, name, short string) (string, bool) {
	a := args[*i]
	for _, n := range []string{name, short} {
		if n == "" {
			continue
		}
		if a == n {
			if *i+1 < len(args) {
				*i++
				return args[*i], true
			}
			return "", true
		}
		if strings.HasPrefix(a, n+"=") {
			return a[len(n)+1:], true
		}
	}
	return "", false
}
