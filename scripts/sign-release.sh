#!/bin/sh
# Signs a draft release, on the maintainer's own machine:
#
#   scripts/sign-release.sh v0.26.0                    # the key minisign keeps by default
#   scripts/sign-release.sh v0.26.0 ~/keys/daedalus.key
#   scripts/sign-release.sh v0.26.0 --publish          # and publish it once it is signed
#
# The release workflow makes the archives and SHA256SUMS into a draft and signs nothing: the release
# key never leaves the maintainer's machine. This downloads the draft's SHA256SUMS, signs
#
#   "daedalus-release <tag>\n" followed by SHA256SUMS exactly as it is
#
# with `minisign -S -l` (legacy: plain Ed25519, which is what OpenSSL, the installers and `dae update`
# check; minisign's default is not), checks the signature against the key the installers carry, and
# puts SHA256SUMS.sig beside it. A release without it installs nowhere, so it is published only after
# this. A draft whose files were built again has to be signed again.
#
# Needs gh, signed in to an account that may edit releases, and minisign.
set -eu

repo="anchor-inference/daedalus-cli"
usage() { echo "usage: $0 <vX.Y.Z tag> [secret key file] [--publish]" >&2; exit 2; }
fail() { echo "$*" >&2; exit 1; }

tag=""
key=""
publish=""
for arg in "$@"; do
  case "$arg" in
    --publish) publish=1 ;;
    -*) usage ;;
    *) if [ -z "$tag" ]; then tag=$arg; elif [ -z "$key" ]; then key=$arg; else usage; fi ;;
  esac
done
[ -n "$tag" ] || usage
command -v gh >/dev/null 2>&1 || fail "gh is not installed: https://cli.github.com"
command -v minisign >/dev/null 2>&1 || fail "minisign is not installed: https://jedisct1.github.io/minisign"
public=$(sed -n 's/^release_keys="\(.*\)"$/\1/p' "$(dirname "$0")/install.sh")
[ -n "$public" ] || fail "there is no release key in install.sh"
[ "$(gh release view "$tag" --repo "$repo" --json isDraft --jq .isDraft)" = true ] || fail "$tag is not a draft release of $repo"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 130' INT TERM
gh release download "$tag" --repo "$repo" --pattern SHA256SUMS --dir "$work"
assets=$(gh release view "$tag" --repo "$repo" --json assets --jq '.assets[].name')
while read -r _ name; do
  printf '%s\n' "$assets" | grep -qxF "$name" || fail "SHA256SUMS names $name, which is not attached to $tag"
done <"$work/SHA256SUMS"
echo "SHA256SUMS of $tag; compare it with the log of the workflow's run before signing:"
cat "$work/SHA256SUMS"

{ printf 'daedalus-release %s\n' "$tag"; cat "$work/SHA256SUMS"; } >"$work/message"
if [ -n "$key" ]; then set -- -s "$key"; else set --; fi
minisign -S -l "$@" -m "$work/message" -x "$work/SHA256SUMS.sig" -t "daedalus-release $tag"
minisign -V -P "$public" -m "$work/message" -x "$work/SHA256SUMS.sig" >/dev/null ||
  fail "that is not the key the installers trust; nothing was uploaded"
gh release upload "$tag" "$work/SHA256SUMS.sig" --repo "$repo" --clobber
if [ -n "$publish" ]; then
  gh release edit "$tag" --repo "$repo" --draft=false
  echo "Published $tag."
else
  echo "Signed. Publish it with: gh release edit $tag --repo $repo --draft=false"
fi
