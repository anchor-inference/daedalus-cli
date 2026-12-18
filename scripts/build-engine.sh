#!/bin/sh
# Builds dae-engine as it is released, into <out>/<os>-<arch>/:
#
#   scripts/build-engine.sh <out folder> <os>/<arch>...
#
# Linux, on amd64 and arm64, is linked statically with musl, so that one file runs on every
# distribution, Alpine and those with an old glibc included. The only C in the engine is its TLS
# library and a few lines of assembly; zig is the C compiler for both processors (cargo-zigbuild), so
# both are built on either. macOS and Windows need their own system, and build both of their
# processors there.
set -eu

[ $# -ge 2 ] || { echo "usage: $0 <out folder> <os>/<arch>..." >&2; exit 2; }
mkdir -p "$1"
out=$(cd "$1" && pwd)
shift
cd "$(dirname "$0")/../engine"
# Go 1.26, which the client is built with, starts on no older macOS either.
export MACOSX_DEPLOYMENT_TARGET=12.0
for target in "$@"; do
  build=build
  exe=dae-engine
  case "$target" in
    linux/amd64) triple=x86_64-unknown-linux-musl build=zigbuild ;;
    linux/arm64) triple=aarch64-unknown-linux-musl build=zigbuild ;;
    darwin/amd64) triple=x86_64-apple-darwin ;;
    darwin/arm64) triple=aarch64-apple-darwin ;;
    windows/amd64) triple=x86_64-pc-windows-msvc exe=dae-engine.exe ;;
    windows/arm64) triple=aarch64-pc-windows-msvc exe=dae-engine.exe ;;
    *) echo "$0: there is no build for $target" >&2; exit 2 ;;
  esac
  rustup target add "$triple"
  cargo "$build" --release --locked -p dae-engine --target "$triple"
  into="$out/${target%/*}-${target#*/}"
  mkdir -p "$into"
  cp "${CARGO_TARGET_DIR:-target}/$triple/release/$exe" "$into/$exe"
done
