#!/bin/sh
# Installs, updates and uses dae on a machine that has nothing of it, against the releases
# scripts/fakerelease serves. On the machine itself, or in a container:
#
#   go run ./scripts/fakerelease dist scripts/test-install.sh
#   go run ./scripts/fakerelease dist docker run --rm --network host -v "$PWD/scripts:/scripts:ro" \
#     -v "$PWD/dist:$PWD/dist:ro" -e DAE_RELEASES -e TEST_KEY -e TEST_VERSION -e TEST_NEXT \
#     -e TEST_ARCHIVE debian:12-slim /scripts/test-install.sh
#
# On Windows it runs in the shell of Git for Windows and installs for the user it runs as. Run as root
# it installs where root does, into /usr/local/bin, so as root only in a container.
set -eu

scripts=$(cd "$(dirname "$0")" && pwd)
home=$(mktemp -d)
trap 'rm -rf "$home"' EXIT
# A path the programs of Windows read too.
case "$(uname -s)" in MINGW* | MSYS* | CYGWIN*) home=$(cygpath -m "$home") ;; esac
path=$PATH
# An installed dae of the person who runs this, their settings and their keys stay out of it.
export HOME="$home" DAEDALUS_CLI_CONFIG_DIR="$home/config" DAEDALUS_CLI_DATA_DIR="$home/data" DAEDALUS_CLI_CREDENTIAL_STORE=file
unset ZDOTDIR XDG_CONFIG_HOME XDG_DATA_HOME GITHUB_PATH PREFIX DAE_NO_MODIFY_PATH || true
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

# lines <text>: the profiles that hold it.
lines() { find "$home" -type f \( -name '.*' -o -name '*.fish' \) -exec grep -lF "$1" {} + || true; }
# terminals <folder>: starts every shell there is here anew, as a login and as a terminal window does,
# and each must find the dae of that folder from another one.
terminals() {
  if [ -n "$exe" ]; then
    # With the PATH Explorer gives to a terminal it starts.
    # shellcheck disable=SC2016 # PowerShell expands it
    says "$(cygpath -w "$1/dae.exe")" powershell -NoProfile -Command '$env:Path = [Environment]::GetEnvironmentVariable("Path", "Machine") + ";" + [Environment]::GetEnvironmentVariable("Path", "User"); cd \; (Get-Command dae).Source; dae --version'
    return
  fi
  # What a session starts with, and nothing of this one's. Where root installs is already on it.
  start=/usr/bin:/bin
  [ "$(id -u)" != 0 ] || start=$path
  for how in "sh -l" "dash -l" "bash -l" "bash -i" "bash -l -i" "zsh -l" "zsh -i" "zsh -l -i" "fish -l" "fish -i" "fish -l -i"; do
    shell=$(command -v "${how%% *}") || continue
    # Into a file: what a system's own profile may leave running would keep a pipe open.
    # shellcheck disable=SC2086 # the options are words
    env -i HOME="$HOME" PATH="$start" TERM=dumb "$shell" ${how#* } -c "cd /; command -v dae; dae --version" >"$home/said" 2>"$home/problems" </dev/null || true
    found=$(tail -n 2 "$home/said" | head -n 1)
    # By where it leads: Fedora's /usr/local/sbin is a link to bin.
    if [ "$(cd "$(dirname "$found")" && pwd -P)/${found##*/}" != "$(cd "$1" && pwd -P)/dae" ] || ! tail -n 1 "$home/said" | grep -q '^dae [0-9]'; then
      cat "$home/said" "$home/problems"
      fail "a new $how does not find $1/dae"
    fi
    printf 'a new %s finds it\n' "$how"
  done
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
      # Windows' own tar, which knows zip: Git brings no unzip to every machine.
      "$(cygpath "$SYSTEMROOT")/System32/tar.exe" -xf "$(cygpath -w "$TEST_ARCHIVE")" -C "$(cygpath -w "$home/unpacked")"
      install -Files "$(cygpath -w "$home/unpacked")"
    }
    ;;
  *)
    bin="$home/.local/bin"
    [ "$(id -u)" != 0 ] || bin=/usr/local/bin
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

step "New terminals"
terminals "$bin"
if [ -z "$exe" ]; then
  left=$(lines "added by the dae installer")
  # Where root installs is on PATH for everybody, so nothing of root's is touched.
  [ "$(id -u)" != 0 ] || [ -z "$left" ] || fail "a line was added to $left"
  folder="$home/a folder's/bin"
  export PREFIX="$folder"
  install "$TEST_ARCHIVE"
  terminals "$folder"
  before=$(cat "$home/.profile")
  install "$TEST_ARCHIVE"
  [ "$(cat "$home/.profile")" = "$before" ] || fail "a second installation changed .profile again"
  install --uninstall
  unset PREFIX
  [ -z "$(ls -A "$folder")" ] || fail "left behind: $(ls -A "$folder")"
  left=$(lines "a folder's")
  [ -z "$left" ] || fail "a line is left in $left"
fi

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

step "Uninstalling"
[ -z "$exe" ] || set -- -Uninstall
[ -n "$exe" ] || set -- --uninstall
says "kept" install "$@"
for program in dae daedalus-cli dae-engine; do
  [ ! -e "$bin/$program$exe" ] || fail "$program is still there"
done
[ -d "$home/data" ] || fail "the conversations are gone"
left=$(lines "added by the dae installer")
[ -z "$left" ] || fail "a line is left in $left"

printf '\nAll of it works.\n'
