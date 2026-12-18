#!/bin/sh
# Installs, updates and uses dae on a machine that has nothing of it, against the releases
# scripts/fakerelease serves. On the machine itself, or in a container:
#
#   go run ./scripts/fakerelease dist scripts/test-install.sh
#   go run ./scripts/fakerelease dist docker run --rm --network host -v "$PWD/scripts:/scripts:ro" \
#     -v "$PWD/dist:$PWD/dist:ro" -e DAE_RELEASES -e TEST_KEY -e TEST_VERSION -e TEST_NEXT \
#     -e TEST_ARCHIVE debian:12-slim /scripts/test-install.sh
#
# On Windows it runs in the shell of Git for Windows and installs for the user it runs as.
set -eu

scripts=$(cd "$(dirname "$0")" && pwd)
home=$(mktemp -d)
trap 'rm -rf "$home"' EXIT
# A path the programs of Windows read too.
case "$(uname -s)" in MINGW* | MSYS* | CYGWIN*) home=$(cygpath -m "$home") ;; esac
# An installed dae of the person who runs this, their settings and their keys stay out of it.
export HOME="$home" DAEDALUS_CLI_CONFIG_DIR="$home/config" DAEDALUS_CLI_DATA_DIR="$home/data" DAEDALUS_CLI_CREDENTIAL_STORE=file
mkdir "$home/project"
cd "$home/project"

step() { printf '\n== %s\n' "$*"; }
fail() { printf 'test-install: %s\n' "$*" >&2; exit 1; }
# says <text> <command...>: the command's output must hold the text. Its status is not looked at: a
# doctor that finds no key fails, rightly.
says() {
  want=$1
  shift
  said=$("$@" 2>&1) || true
  printf '%s\n' "$said"
  case "$said" in *"$want"*) ;; *) fail "$* did not say: $want" ;; esac
}

case "$(uname -s)" in
  MINGW* | MSYS* | CYGWIN*)
    bin="$(cygpath "$LOCALAPPDATA")/Programs/daedalus-cli"
    exe=.exe
    sed "s|^\$ReleaseKeys = .*|\$ReleaseKeys = @('$TEST_KEY')|" "$scripts/install.ps1" >"$home/install.ps1"
    # Windows PowerShell 5.1, the one every Windows has.
    install() { powershell -NoProfile -ExecutionPolicy Bypass -File "$(cygpath -w "$home/install.ps1")" "$@"; }
    install_archive() {
      mkdir "$home/unpacked"
      unzip -q "$TEST_ARCHIVE" -d "$home/unpacked"
      install -Files "$(cygpath -w "$home/unpacked")"
    }
    ;;
  *)
    bin="$home/.local/bin"
    exe=""
    sed "s|^release_keys=.*|release_keys=\"$TEST_KEY\"|" "$scripts/install.sh" >"$home/install.sh"
    # From a pipe, as it is run in real life.
    install() { sh -s -- "$@" <"$home/install.sh"; }
    install_archive() { install "$TEST_ARCHIVE"; }
    ;;
esac

step "The archive as it is released"
install_archive
says "dae $TEST_VERSION" "$bin/dae$exe" --version
works() { says "$TEST_VERSION (process" "$bin/dae$exe" doctor; }
works

step "A turn with scripted models"
cat >"$home/script.json" <<'JSON'
{"replies": {"main": [
  {"text": "Let me write it.", "tools": [{"name": "Write", "input": {"file_path": "made.txt", "content": "made by dae\n"}}]},
  {"text": "It is done."}]}}
JSON
if [ -n "$exe" ]; then
  printf '@"%s" --script "%s"\r\n' "$(cygpath -w "$bin/dae-engine.exe")" "$(cygpath -w "$home/script.json")" >"$home/engine.cmd"
  engine=$(cygpath -w "$home/engine.cmd")
else
  printf '#!/bin/sh\nexec "%s" --script "%s"\n' "$bin/dae-engine" "$home/script.json" >"$home/engine.sh"
  chmod +x "$home/engine.sh"
  engine="$home/engine.sh"
fi
says "It is done." env DAE_ENGINE="$engine" "$bin/dae$exe" -p "write it" </dev/null
says "made by dae" cat made.txt

step "The newest release, and others by dae update"
install
says "dae $TEST_NEXT" "$bin/dae$exe" --version
says "is installed already" "$bin/dae$exe" update
says "dae $TEST_VERSION is installed in place of $TEST_NEXT" "$bin/dae$exe" update "$TEST_VERSION"
works
says "dae $TEST_NEXT is out" "$bin/dae$exe" update --check
cp "$bin/dae-engine$exe" "$home/right$exe"
says "dae $TEST_NEXT is installed in place of $TEST_VERSION" "$bin/dae$exe" update

step "An engine that is not the client's"
# The newer engine says its number when asked for it alone, and to the client what it was built as.
says "they work only together" "$bin/dae$exe" doctor
mv "$bin/dae-engine$exe" "$home/wrong$exe"
says "dae $TEST_VERSION is installed" "$bin/dae$exe" update "$TEST_VERSION"
# What a copy by hand, or an update cut short, leaves.
cp "$home/wrong$exe" "$bin/dae-engine$exe"
says "dae $TEST_VERSION is installed again" "$bin/dae$exe" update "$TEST_VERSION"
works
[ "$(cksum <"$home/right$exe")" = "$(cksum <"$bin/dae-engine$exe")" ] || fail "the engine is not the released one"
left=$(find "$bin" -name '*.replaced-*' -o -name '.dae-*')
# Windows keeps the program that did the last update, which still ran, until the next one.
[ -z "$left" ] || [ -n "$exe" ] || fail "left behind: $left"

printf '\nAll of it works.\n'
