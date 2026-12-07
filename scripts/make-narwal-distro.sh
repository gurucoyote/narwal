#!/bin/sh
# Builds the rootfs tar that narwal.exe carries on Windows: the Linux binary and
# the few files WSL needs to start it.
#
#   scripts/make-narwal-distro.sh --out narwal-wsl.tgz
#   scripts/make-narwal-distro.sh --embed      (also into cmd/narwal/distro/)
#
# The tar holds no shell and no busybox. WSL starts the program with --exec, so
# a shell would only be weight; the measurements that prove it are in
# docs/measurements.md, "eine Distro ohne Shell" (07.12.2026).
#
# The contents are fixed: /bin/narwal (static), /bin/mount, /etc/passwd,
# /etc/group, the CA bundle for registry pulls, an empty fstab, and empty
# /proc /dev /tmp /root /home/narwal /mnt.
# Nothing from the home directory goes in - a previous build packed a pulled
# image that way (docs/measurements.md, same section).
set -eu

out=narwal-wsl.tgz
arch=amd64
ca=/etc/ssl/certs/ca-certificates.crt
embed=

while [ $# -gt 0 ]; do
	case $1 in
	--out) out=$2; shift 2 ;;
	--arch) arch=$2; shift 2 ;;
	--ca) ca=$2; shift 2 ;;
	--embed) embed=1; shift ;;
	-h | --help) sed -n '2,16p' "$0"; exit 0 ;;
	*)
		echo "make-narwal-distro: unknown argument $1" >&2
		exit 2
		;;
	esac
done

if [ ! -r "$ca" ]; then
	echo "make-narwal-distro: no CA bundle at $ca; name one with --ca" >&2
	exit 1
fi

# The tar is built from a scratch directory, never from the working tree, so a
# stale file cannot slip in.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
root=$work/rootfs
mkdir -p "$root"/bin "$root"/etc/ssl/certs "$root"/proc "$root"/dev "$root"/tmp \
	"$root"/root "$root"/home/narwal "$root"/var/tmp "$root"/mnt

CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w" \
	-o "$root/bin/narwal" ./cmd/narwal

# WSL's /init mounts C: and the rest by calling /bin/mount for drvfs, so the
# rootfs needs one. Without it /mnt/c stays empty and every Windows path narwal
# is handed points at nothing (docs/measurements.md, "der C:-Mount").
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w" \
	-o "$root/bin/mount" ./cmd/mount
# An empty fstab keeps "mount -a" quiet at every start.
: >"$root/etc/fstab"

cp "$ca" "$root/etc/ssl/certs/ca-certificates.crt"
printf 'root:x:0:0:root:/root:/bin/sh\nnarwal:x:1000:1000:narwal:/home/narwal:/bin/sh\n' >"$root/etc/passwd"
printf 'root:x:0:\nnarwal:x:1000:\n' >"$root/etc/group"
printf 'root:!:19000:0:99999:7:::\nnarwal:!:19000:0:99999:7:::\n' >"$root/etc/shadow"
chmod 640 "$root/etc/shadow"
chmod 1777 "$root/tmp" "$root/var/tmp"
chmod 755 "$root/root" "$root/home/narwal"

# Reproducible: same bytes for the same binary, so a release can name a hash.
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner \
	-czf "$out" -C "$root" .

if [ -n "$embed" ]; then
	mkdir -p cmd/narwal/distro
	cp "$out" cmd/narwal/distro/narwal-wsl.tgz
	echo "make-narwal-distro: embedded copy at cmd/narwal/distro/narwal-wsl.tgz"
fi

bytes=$(wc -c <"$out")
echo "make-narwal-distro: $out, $bytes bytes, arch $arch"
