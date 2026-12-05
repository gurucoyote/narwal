//go:build linux

// Package narwal runs OCI images as short-lived boxes: pull an image from a
// registry, start it in its own namespaces, stop it.
//
// No daemon, no socket, no shared database. A box is a process tree plus a
// directory that holds its specification and its log; when the process tree is
// gone the box is gone.
//
// Scope, deliberately: images, bind mounts, network none or host, several boxes
// at once. No compose, no Docker API, no build. Those are stage 2 and they are
// what makes the difference between this and kiri.
package narwal

import (
	"fmt"
	"os"
	"sort"
	"strings"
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
  ps [--all]           list running boxes (--all: stopped ones too)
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
  compose [-f FILE] config | up [-d] [--no-build] | down | ps [--format=json]
                       read compose.yaml, start its services on their project
                       network (with DROP rules between networks, like docker)
                       and remove them again
  cache ls | prune [MiB]
                       show or prune the build cache
  rmi IMAGE            remove an image from the store
  logs NAME            print a box's output
  stop NAME            stop a box
  rm NAME              stop and forget a box
  version              print the version

Flags of run:
  --name NAME          name the box (default: generated)
  -d, --detach         start and return instead of waiting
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
  --rootfs DIR         run DIR as the root filesystem instead of an image
  --shell              start /bin/sh instead of the image's command

Flags of ps, images and version:
  --format json        print Docker's JSON: one object per line

Flags of cp:
  BOX:/path            a path inside a box, or inside an image that is in the store
  -                    a tar stream on stdout (source) or stdin (destination)

Environment:
  NARWAL_ROOT          store directory (default: $HOME/.cache/narwal)
`

// Version is what "narwal version" reports; keep it in step with the stage.
const Version = "0.1.0"

func versionString() string {
	return "narwal " + Version + " (akmesh, stage 1)"
}

// Run is the entry point the akmesh binary reaches for "narwal".
func Run(cmd string, args []string, stdin *os.File, stdout, stderr *os.File) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprint(stdout, usage)
		return 0
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "pull":
		return runPull(rest, stdout, stderr)
	case "images":
		return runImages(rest, stdout, stderr)
	case "run":
		return runRun(rest, stdin, stdout, stderr)
	case "ps":
		return runPS(rest, stdout, stderr)
	case "logs":
		return runLogs(rest, stdout, stderr)
	case "stop":
		return runStop(rest, stdout, stderr, false)
	case "rm":
		return runStop(rest, stdout, stderr, true)
	case "version":
		return runVersion(rest, stdout)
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

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
