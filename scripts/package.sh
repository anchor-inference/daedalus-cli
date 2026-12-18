#!/bin/sh
# Packs the archives of a release and their SHA256SUMS:
#
#   scripts/package.sh <engines folder> <out folder> [<os>/<arch>...]
#
# The engines are what scripts/build-engine.sh made, each on its own system; the clients are built
# here, for every system from any. Without a list all six are packed, and a missing engine is an error.
#
#   daedalus-cli-<os>-<arch>.tar.gz     Linux and macOS
#   daedalus-cli-<os>-<arch>.zip        Windows
#
# An archive is flat: daedalus-cli, dae-engine, LICENSE, and THIRD_PARTY_LICENSES with the licences of
# everything inside and where the source of the agent core is, which its licence (MPL-2.0) asks for. A
# tarball, not a zip, for Linux and macOS: it keeps the executables' mode. Every file carries the
# commit's time and no owner, so the same engines and commit pack into the same bytes.
#
# EXTRA_LDFLAGS is added to the client's: scripts/test-install.sh links in a release key of its own.
set -eu

[ $# -ge 2 ] || { echo "usage: $0 <engines folder> <out folder> [<os>/<arch>...]" >&2; exit 2; }
here=$(cd "$(dirname "$0")/.." && pwd)
engines=$(cd "$1" && pwd)
mkdir -p "$2"
out=$(cd "$2" && pwd)
shift 2
[ $# -gt 0 ] || set -- linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64
for tool in go cargo tar gzip zip sha256sum; do
  command -v "$tool" >/dev/null 2>&1 || { echo "package.sh: $tool is needed" >&2; exit 1; }
done
version=$("$here/scripts/version.sh")
epoch=${SOURCE_DATE_EPOCH:-$(git -C "$here" log -1 --format=%ct)}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 130' INT TERM

(cd "$here" && go run ./scripts/licences) >"$work/THIRD_PARTY_LICENSES"
rm -f "$out"/daedalus-cli-*.tar.gz "$out"/daedalus-cli-*.zip "$out/SHA256SUMS"
for target in "$@"; do
  name="${target%/*}-${target#*/}"
  exe=""
  [ "${target%/*}" != windows ] || exe=.exe
  stage="$work/$name"
  mkdir "$stage"
  cp "$engines/$name/dae-engine$exe" "$stage/"
  # An engine left over from another commit would be refused by the client of this one, on every
  # machine it is installed on.
  grep -aq "$version" "$stage/dae-engine$exe" || { echo "package.sh: the engine for $target is not version $version" >&2; exit 1; }
  (cd "$here" && CGO_ENABLED=0 GOOS=${target%/*} GOARCH=${target#*/} go build -trimpath -ldflags "-s -w -X main.version=$version${EXTRA_LDFLAGS:+ $EXTRA_LDFLAGS}" \
    -o "$stage/daedalus-cli$exe" ./cmd/daedalus-cli)
  cp "$here/LICENSE" "$work/THIRD_PARTY_LICENSES" "$stage/"
  chmod 0755 "$stage/daedalus-cli$exe" "$stage/dae-engine$exe"
  chmod 0644 "$stage/LICENSE" "$stage/THIRD_PARTY_LICENSES"
  touch -d "@$epoch" "$stage"/*
  if [ -n "$exe" ]; then
    (cd "$stage" && TZ=UTC zip -q -X "$out/daedalus-cli-$name.zip" "daedalus-cli$exe" "dae-engine$exe" LICENSE THIRD_PARTY_LICENSES)
  else
    tar -C "$stage" --owner=0 --group=0 --numeric-owner -cf - daedalus-cli dae-engine LICENSE THIRD_PARTY_LICENSES |
      gzip -n -9 >"$out/daedalus-cli-$name.tar.gz"
  fi
done

(cd "$out" && sha256sum daedalus-cli-* >"$work/SHA256SUMS")
mv "$work/SHA256SUMS" "$out/SHA256SUMS"
cat "$out/SHA256SUMS"
