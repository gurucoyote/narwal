#!/bin/sh
# Package one download for a release: build the binary for one target, check
# what was built, wrap it as tar.gz (linux) or zip (windows) beside LICENSE,
# README.md and NOTICE, and write the checksum.
#
#	./scripts/package-release.sh VERSION TARGET [OUTDIR]
#
#	VERSION  the tag, v0.1.0
#	TARGET   linux/amd64, linux/arm64, windows/amd64
#	OUTDIR   where the archives and SHA256SUMS land, default dist
#
# There are no cuts: narwal is one binary, and a download is the whole command.
# macOS is not published - nothing here has ever run a box on it, and a
# download that was never tried is worse than no download.
#
# The package name carries the target, the binary inside is always called
# narwal ("narwal.exe" on Windows), so every command line in the documentation
# reads the same whatever the package is called.
#
# Windows needs the rootfs embedded, or wsl-init would ask for --tar on a
# machine that has no tar to give it. The checks below prove the tag was used
# (the build info names it) and that the rootfs is inside (the size says so).
#
# The script exists so that the release workflow and a local run take the same
# steps; the workflow must not own a second copy of this logic.
set -eu

if [ $# -lt 2 ]; then
	sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//' >&2
	exit 2
fi

VERSION=$1
TARGET=$2
OUTDIR=${3:-dist}

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

case "$TARGET" in
linux/*) GOOS=linux; GOARCH=${TARGET#*/} ;;
windows/*) GOOS=windows; GOARCH=${TARGET#*/} ;;
*) echo "package-release: unknown target $TARGET" >&2; exit 2 ;;
esac
# Exported, or the go build below would quietly build for the host: a first
# version assigned them without exporting, and the "arm64" and "windows"
# packages held x86-64 Linux binaries - the type checks caught it.
export GOOS GOARCH

if [ "$GOOS" = windows ] && [ "$GOARCH" != amd64 ]; then
	echo "package-release: the WSL rootfs is built for amd64; $TARGET has no rootfs" >&2
	exit 2
fi

NAME="narwal-${VERSION}-${GOOS}-${GOARCH}"
BIN=narwal
[ "$GOOS" = windows ] && BIN=narwal.exe
LD="-s -w -X github.com/gurucoyote/narwal/internal/version.Version=$VERSION"

if [ "$GOOS" = windows ]; then
	./scripts/make-narwal-distro.sh --embed --arch "$GOARCH"
	CGO_ENABLED=0 go build -trimpath -tags narwal_distro -ldflags "$LD" -o "$BIN" ./cmd/narwal
else
	CGO_ENABLED=0 go build -trimpath -ldflags "$LD" -o "$BIN" ./cmd/narwal
fi

# What was built, checked rather than assumed.
go version -m "$BIN" | grep -q 'github.com/gurucoyote/narwal/cmd/narwal' || {
	echo "package-release: $BIN is not the narwal command" >&2
	exit 1
}
# The build settings name the machine the binary is for. Without this check a
# missing export built for the host and only the package name said arm64.
for setting in "GOOS=$GOOS" "GOARCH=$GOARCH"; do
	go version -m "$BIN" | grep -Eq "build[[:space:]]+$setting\$" || {
		echo "package-release: $BIN was not built for $GOOS/$GOARCH" >&2
		exit 1
	}
done
if [ "$GOOS" = windows ]; then
	go version -m "$BIN" | grep -q -- '-tags=narwal_distro' || {
		echo "package-release: $BIN carries no narwal_distro tag, so no rootfs" >&2
		exit 1
	}
	rootfs=$(wc -c <cmd/narwal/distro/narwal-wsl.tgz | tr -d ' ')
	size=$(wc -c <"$BIN" | tr -d ' ')
	# The embedded tar is compressed; a binary without it is roughly 2,4 MB.
	[ "$size" -gt $((rootfs + 1000000)) ] || {
		echo "package-release: $BIN is $size bytes, the rootfs alone $rootfs; it is not inside" >&2
		exit 1
	}
	echo "rootfs in the binary: $rootfs of $size bytes"
elif [ "$GOARCH" = "$(go env GOHOSTARCH)" ] && [ "$GOOS" = "$(go env GOHOSTOS)" ]; then
	# Same machine as the host: the binary can answer for itself. GOHOSTARCH,
	# not GOARCH - GOARCH carries the target we exported, so "host" would mean
	# "the target" and a first version tried to run the arm64 binary here.
	got=$("./$BIN" version)
	[ "$got" = "narwal $VERSION" ] || {
		echo "package-release: $BIN reports '$got', want 'narwal $VERSION'" >&2
		exit 1
	}
	"./$BIN" --help >/dev/null
fi

DIR="$OUTDIR/$NAME"
rm -rf "$DIR"
mkdir -p "$DIR"
cp "$BIN" "$DIR/"
[ "$GOOS" = windows ] || chmod 0755 "$DIR/$BIN"
cp LICENSE README.md NOTICE "$DIR/"

if [ "$GOOS" = windows ]; then
	if command -v zip >/dev/null 2>&1; then
		(cd "$OUTDIR" && zip -q -r "$NAME.zip" "$NAME")
	else
		echo "package-release: zip missing, $DIR left unpacked" >&2
	fi
	archive="$OUTDIR/$NAME.zip"
else
	if command -v tar >/dev/null 2>&1; then
		tar -czf "$OUTDIR/$NAME.tar.gz" -C "$OUTDIR" "$NAME"
	else
		echo "package-release: tar missing, $DIR left unpacked" >&2
	fi
	archive="$OUTDIR/$NAME.tar.gz"
fi

if [ -f "$archive" ] && command -v sha256sum >/dev/null 2>&1; then
	(cd "$OUTDIR" && sha256sum "$(basename "$archive")" >>SHA256SUMS)
fi

echo "packaged: $NAME"
