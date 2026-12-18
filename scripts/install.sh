#!/bin/sh
# Installs dae: the client daedalus-cli, its engine dae-engine beside it, and the name dae, a link to
# the client.
#
#   install.sh                          the newest release
#   install.sh --tag v0.26.0            that release
#   install.sh --from-source            build the checkout this script is in
#   install.sh <folder or .tar.gz>      programs already built or downloaded
#   install.sh --no-modify-path         leave the shells' profiles alone; DAE_NO_MODIFY_PATH=1 too
#   install.sh --uninstall              take the programs and the lines in the profiles away again
#   PREFIX=/opt/dae/bin install.sh      another folder than ~/.local/bin, or /usr/local/bin for root
#
# Where new terminals would not find that folder, one marked line at the end of the profiles of the
# shells that are here puts it on PATH.
#
# A release is installed only if SHA256SUMS.sig is the project's signature over its tag and
# SHA256SUMS, and the archive matches SHA256SUMS. The signature proves who published the release,
# wherever the files came from; the checksum catches a broken download. `dae update` checks the same.
#
# DAE_RELEASES names another place to take releases from; it says so when it is set.
set -eu

# The project's release key: the base64 line of a minisign public key, id A18524FA935353DF, the same
# one the Daedalus desktop application trusts (desktop/SIGNING.md in its repository) and the one in
# internal/update/release.go. This script comes over TLS and unsigned, so it cannot vouch for itself:
# compare the fingerprint it prints with the one in the README.
release_keys="RWTfU1OT+iSFoaxGzNfGzkwHdVs2o8WmnCzBUo/LBUw2L4ssGN4xYx/2"

repo="anchor-inference/daedalus-cli"
releases="${DAE_RELEASES:-https://github.com/$repo/releases}"
# A container, or a service, may start this with neither.
HOME=${HOME:-}
SHELL=${SHELL:-}

say() { printf '%s\n' "$*"; }
fail() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

usage() {
  say "usage: install.sh [--no-modify-path] [--tag vX.Y.Z | --from-source | <folder or .tar.gz with both programs>]
       install.sh --uninstall" >&2
  exit 2
}

mode=release
tag=""
src=""
modify_path=yes
case "${DAE_NO_MODIFY_PATH:-0}" in 0) ;; *) modify_path="" ;; esac
while [ $# -gt 0 ]; do
  case "$1" in
    --from-source) mode=source ;;
    --uninstall) mode=uninstall ;;
    --no-modify-path) modify_path="" ;;
    --tag)
      [ $# -ge 2 ] || usage
      tag=$2
      shift
      ;;
    -*) usage ;;
    *)
      [ -z "$src" ] || usage
      src=$1
      mode=files
      ;;
  esac
  shift
done

if [ -n "${PREFIX:-}" ]; then
  dest=${PREFIX%/}
  case "$dest" in /*) ;; *) dest="$(pwd)/$dest" ;; esac
elif [ "$(id -u)" = 0 ]; then
  # On everybody's PATH already, and what root installs is for everybody.
  dest=/usr/local/bin
else
  [ -n "$HOME" ] || fail "HOME is not set; name a folder with PREFIX"
  dest="$HOME/.local/bin"
fi

work=$(mktemp -d)
new=""
made=""
clean() {
  rm -rf "$work" ${new:+"$new"}
  [ -z "$made" ] || rmdir "$dest" 2>/dev/null || true
}
trap clean EXIT
trap 'exit 130' INT TERM

# The line in a profile. It is whole in itself and reads no other file: one that has gone would stop
# dash, and with it a login, at that line. A folder that is on PATH is not added again, so it does not
# matter how many profiles a shell reads, or how often.
marker="# added by the dae installer"
# At the end of the line in a file that was not there before, so that uninstalling deletes it.
alone=", with this file"

# spelled <characters>: the folder as it stands between double quotes in a profile, those characters
# escaped, and from $HOME where it is below it: people share their profiles between machines.
spelled() {
  rest=$dest
  case "$HOME" in
    "" | /) ;;
    *) case "$dest" in "$HOME"/*) printf '%s' "\$HOME" && rest=${dest#"$HOME"} ;; esac ;;
  esac
  printf '%s\n' "$rest" | sed "s/[$1]/\\\\&/g"
}
quoted=$(spelled '\\"$`')
export_line="export PATH=\"$quoted:\$PATH\""
sh_line="case \":\$PATH:\" in *\":$quoted:\"*) ;; *) $export_line ;; esac $marker"
quoted=$(spelled '\\"$')
fish_now="set -gx PATH \"$quoted\" \$PATH"
fish_line="contains -- \"$quoted\" \$PATH; or $fish_now $marker"

# each_profile <command>: runs it with every file that gets the line, and the line.
each_profile() {
  # Read by every login shell but zsh and fish, and by the desktops that start one. bash reads it only
  # if it has no .bash_profile and no .bash_login, so neither is ever created here: it would hide this.
  "$1" "$HOME/.profile" "$sh_line"
  for file in "$HOME/.bash_profile" "$HOME/.bash_login"; do
    [ ! -e "$file" ] || "$1" "$file" "$sh_line"
  done
  # What bash reads in a terminal window on Linux, which is not a login.
  ! used bash "$HOME/.bashrc" || "$1" "$HOME/.bashrc" "$sh_line"
  zsh=${ZDOTDIR:-}
  # Mostly set in .zshenv, which only zsh itself reads.
  if [ -z "$zsh" ] && have zsh; then zsh=$(zsh -c 'printf "\n%s\n" "${ZDOTDIR:-}"' </dev/null 2>/dev/null | tail -n 1); fi
  [ -d "$zsh" ] || zsh=$HOME
  # .zprofile for a login that is not interactive. Not .zshenv: the system's own zprofile may set PATH
  # anew after it.
  for file in "$zsh/.zshrc" "$zsh/.zprofile"; do
    ! used zsh "$file" || "$1" "$file" "$sh_line"
  done
  file="${XDG_CONFIG_HOME:-"$HOME/.config"}/fish/conf.d/daedalus-cli.fish"
  ! used fish "$file" || "$1" "$file" "$fish_line"
}

# used <shell> <file>: whether that shell is here, or was.
used() {
  have "$1" || [ "${SHELL##*/}" = "$1" ] || [ -e "$2" ]
}

# has_line <file> <line>
has_line() { LC_ALL=C grep -qxF -e "$2" -e "$2$alone" "$1" 2>/dev/null; }

# has_own <file>: whether a line of the owner's puts the folder on PATH whatever happens. One inside a
# condition does not count. The .profile of Debian and its kin is such a one: it adds ~/.local/bin if
# the folder was there at login, and terminal windows do not log in.
has_own() {
  LC_ALL=C dest=$dest awk '
    /^(export[ \t]+)?PATH=/ {
      sub(/^[^=]*=/, ""); sub(/;.*/, ""); sub(/[ \t]+#.*/, ""); gsub(/["\047{}]/, "")
      if (!/\$PATH/) found = 0
      n = split($0, part, ":")
      for (i = 1; i <= n; i++) {
        sub(/^~\//, "$HOME/", part[i])
        if (index(part[i], "$HOME/") == 1) part[i] = ENVIRON["HOME"] substr(part[i], 6)
        if (part[i] == ENVIRON["dest"]) found = 1
      }
    }
    END { exit !found }' "$1" 2>/dev/null
}

changed=""
refused=""
# add_line <file> <line>: to the end, through a link if it is one, and nothing else in it is written.
add_line() {
  start=""
  end=""
  if [ -e "$1" ]; then
    if has_line "$1" "$2" || has_own "$1"; then return 0; fi
    # The last line may have no end of its own.
    [ -z "$(tail -c 1 "$1" 2>/dev/null)" ] || start="
"
  else
    end=$alone
    mkdir -p "$(dirname "$1")" 2>/dev/null || true
  fi
  if (printf '%s%s%s\n' "$start" "$2" "$end" >>"$1") 2>/dev/null; then
    changed="$changed
  $1"
  else
    refused="$refused
  $1"
  fi
}

# remove_line <file> <line>. The file is written, not replaced: a link stays one, and the mode and the
# owner stay.
remove_line() {
  has_line "$1" "$2" || return 0
  if LC_ALL=C line=$2 alone=$alone awk '$0 != ENVIRON["line"] && $0 != ENVIRON["line"] ENVIRON["alone"]' "$1" >"$work/profile"; then
    if [ ! -s "$work/profile" ] && [ ! -L "$1" ] && LC_ALL=C grep -qxF -e "$2$alone" "$1"; then
      rm -f "$1" 2>/dev/null || true
    else
      (cat "$work/profile" >"$1") 2>/dev/null || true
    fi
  fi
  if has_line "$1" "$2"; then
    refused="$refused
  $1"
  else
    changed="$changed
  $1"
  fi
}

# on_every_path: whether the system itself puts the folder on PATH. That it is on the PATH of this
# process says nothing: it may have been put there for this terminal only.
on_every_path() {
  case "$dest" in /usr/local/bin | /usr/bin | /bin) return 0 ;; esac
  # Where macOS takes it from.
  cat /etc/paths /etc/paths.d/* 2>/dev/null | grep -qxF -e "$dest"
}

# reach: makes new terminals find the folder, and says how this one does.
reach() {
  now=$export_line
  [ "${SHELL##*/}" != fish ] || now=$fish_now
  if [ -n "$modify_path" ] && [ -n "${GITHUB_PATH:-}" ] && ! grep -qxF -e "$dest" "$GITHUB_PATH" 2>/dev/null; then
    (printf '%s\n' "$dest" >>"$GITHUB_PATH") 2>/dev/null || true
  fi
  if on_every_path; then
    :
  elif [ -z "$modify_path" ]; then
    say "The profiles were left alone. If dae is not found, this line in your shell's profile puts it on PATH:"
    say "  $now"
  else
    case "$dest" in
      *:* | *"
"*)
        say "$dest cannot be on a PATH, for the character in its name. Start dae as $dest/dae"
        return 0
        ;;
    esac
    [ -z "$HOME" ] || each_profile add_line
    [ -z "$changed" ] || say "New terminals find it: one line that puts the folder on PATH was added to$changed"
    [ -z "$refused" ] || say "These could not be written. Add this line to them yourself, or to what makes them:$refused
  $now"
    case "${SHELL##*/}" in
      "" | sh | bash | dash | ash | ksh* | mksh | zsh | fish) ;;
      *) say "Your shell, $SHELL, reads none of these: add $dest to its PATH." ;;
    esac
  fi

  case ":$PATH:" in *":$dest:"*) search=$PATH ;; *) search="$dest:$PATH" ;; esac
  first=$(PATH=$search command -v dae) || first=""
  case "$first" in
    "$dest"/*) first="" ;;
    /*) [ "$(cd "${first%/*}" && pwd -P)" != "$(cd "$dest" && pwd -P)" ] || first="" ;;
    *) first="" ;;
  esac
  start=${short:-daedalus-cli}
  if [ -z "$short" ]; then
    say "$dest/dae is another program and was left alone: start this one as daedalus-cli."
  elif [ -n "$first" ]; then
    start="$dest/dae"
    say "Another dae comes first on your PATH: $first. Until it is gone, start this one by its whole name."
  fi
  case ":$PATH:" in
    *":$dest:"*) say "To start it, in any folder: $start" ;;
    *)
      if [ -n "$modify_path" ]; then
        say "To use it in this terminal too, run this here once, or open a new terminal:"
        say "  $now"
      fi
      say "Then, in any folder: $start"
      ;;
  esac
}

# ours: whether the name dae in the folder is free or the link to the client. There are other programs
# of this name, and they are nobody's to overwrite.
ours() {
  if [ -L "$dest/dae" ]; then
    case "$(readlink "$dest/dae")" in daedalus-cli | "$dest/daedalus-cli") return 0 ;; esac
    return 1
  fi
  [ ! -e "$dest/dae" ]
}

# place <folder>: the one step every way in ends with. Both programs are copied beside the old ones
# and started there, in the folder they will run from: the one for temporary files may not allow it.
# Then each is renamed over the old one, so one that is running keeps its own file. The client goes
# last: it is what people start, and it refuses an engine that is not its own.
place() {
  for program in dae-engine daedalus-cli; do
    if [ ! -f "$1/$program" ] || [ -L "$1/$program" ]; then
      fail "there is no $program in $2; nothing was installed"
    fi
  done
  [ -d "$dest" ] || made=yes
  if ! mkdir -p "$dest" 2>/dev/null || ! new=$(mktemp -d "$dest/.dae-new-XXXXXX" 2>/dev/null); then
    fail "$dest cannot be written to; name another folder with PREFIX. Nothing was installed"
  fi
  cp "$1/dae-engine" "$1/daedalus-cli" "$new/" || fail "the programs could not be copied to $dest; nothing was installed"
  chmod 0755 "$new/dae-engine" "$new/daedalus-cli"
  # A build for another system fails here and not after it has replaced one that works. Their input is
  # not this script's, which the shell may still be reading.
  engine=$("$new/dae-engine" --version </dev/null) || fail "dae-engine does not start on this machine; nothing was installed"
  client=$("$new/daedalus-cli" --version </dev/null) || fail "daedalus-cli does not start on this machine; nothing was installed"
  [ "${engine#dae-engine }" = "${client#dae }" ] || fail "the two programs are of different versions ($engine, $client); nothing was installed"
  short=""
  ! ours || short=dae
  mv -f "$new/dae-engine" "$dest/dae-engine"
  mv -f "$new/daedalus-cli" "$dest/daedalus-cli"
  made=""
  [ -z "$short" ] || ln -sf daedalus-cli "$dest/dae"
  say "Installed $client: ${short:+dae, }daedalus-cli and dae-engine in $dest"
  reach
}

uninstall() {
  found=""
  if [ -L "$dest/dae" ] && ours; then found=dae; fi
  for program in daedalus-cli dae-engine; do
    [ ! -f "$dest/$program" ] || found="$found $program"
  done
  for program in $found; do
    rm -f "$dest/$program" 2>/dev/null || fail "$dest/$program could not be deleted; run this as the user who installed it"
  done
  # What an update cut short leaves.
  rm -rf "$dest"/dae-engine.replaced-* "$dest"/daedalus-cli.replaced-* "$dest"/.dae-update-* "$dest"/.dae-new-* 2>/dev/null || true
  if [ -n "$found" ]; then
    say "Removed from $dest: ${found# }"
  else
    say "There is no dae in $dest."
    other=$(command -v daedalus-cli) || other=""
    [ -z "$other" ] || say "There is one in ${other%/*}. To remove that, set PREFIX to this folder, as the user who installed it."
  fi
  [ -z "$HOME" ] || each_profile remove_line
  [ -z "$changed" ] || say "The line that put it on PATH was taken out of$changed"
  [ -z "$refused" ] || say "These could not be written. Take the line that ends in '$marker' out yourself:$refused"
  case "$(uname -s)" in
    Darwin) config="$HOME/Library/Application Support/daedalus-cli" data="$HOME/Library/Application Support/daedalus-cli/data" ;;
    *) config="${XDG_CONFIG_HOME:-"$HOME/.config"}/daedalus-cli" data="${XDG_DATA_HOME:-"$HOME/.local/share"}/daedalus-cli" ;;
  esac
  [ -z "${DAEDALUS_CLI_CONFIG_DIR:-}" ] || config=$DAEDALUS_CLI_CONFIG_DIR data=$DAEDALUS_CLI_CONFIG_DIR/data
  data=${DAEDALUS_CLI_DATA_DIR:-$data}
  say "Your settings and conversations were kept, if there are any. Delete these folders to lose them too:"
  say "  $config"
  say "  $data"
  say "Keys you gave dae are in the system's keychain, under daedalus-cli, or in the first folder."
}

if [ "$mode" = uninstall ]; then
  uninstall
  exit 0
fi

# unpack <archive>: into $work/unpacked.
unpack() {
  mkdir "$work/unpacked"
  tar -xzf "$1" -C "$work/unpacked" || fail "$1 could not be unpacked; nothing was installed"
}

if [ "$mode" = files ]; then
  if [ -d "$src" ]; then
    # Copied first: what is checked for starting is not changed where it lies.
    mkdir "$work/given"
    cp "$src/dae-engine" "$src/daedalus-cli" "$work/given/" || fail "$src does not hold both programs"
    place "$work/given" "$src"
  else
    [ -f "$src" ] || fail "$src is neither a folder nor a file"
    unpack "$src"
    place "$work/unpacked" "$src"
  fi
  exit 0
fi

if [ "$mode" = source ]; then
  # The checkout is the folder this script sits in, so this works only from a clone, never from a
  # pipe: there is nothing to build there.
  case "$0" in
    */*) here=$(cd "$(dirname "$0")/.." && pwd) ;;
    *) fail "--from-source builds the checkout this script is in; run it as scripts/install.sh from a clone" ;;
  esac
  [ -f "$here/engine/Cargo.toml" ] || fail "$here is not the source folder of dae"
  missing=""
  have go || missing="$missing
  Go, for the client: https://go.dev/dl"
  have cargo || missing="$missing
  Rust, for the engine: https://rustup.rs"
  have cc || have gcc || have clang || missing="$missing
  a C compiler, for the engine's TLS library: on Debian and Ubuntu apt install build-essential, on macOS xcode-select --install"
  [ -z "$missing" ] || fail "building from source needs what is not here:$missing
Or install a release, without --from-source."
  version=$("$here/scripts/version.sh")
  say "Building the engine; the first time takes some minutes..."
  (cd "$here/engine" && cargo build --release --locked -p dae-engine) || fail "the engine was not built"
  mkdir "$work/built"
  cp "${CARGO_TARGET_DIR:-$here/engine/target}/release/dae-engine" "$work/built/"
  say "Building the client..."
  (cd "$here" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$work/built/daedalus-cli" ./cmd/daedalus-cli) ||
    fail "the client was not built"
  place "$work/built" "the build"
  exit 0
fi

have awk || fail "awk is needed to check the release's signature; nothing was installed"

# get <address> <file>: prints the code the server answered with.
# newest: prints the address releases/latest leads to. GitHub answers it with a redirect to the newest
# release's page, whose last part is the tag. The API would say the same in JSON, sixty times an hour
# for everyone behind one address.
#
# The curl of Ubuntu's snap sees neither the folder for temporary files nor hidden ones.
curl=$(command -v curl) || curl=""
case "$curl" in /snap/*) curl="" ;; esac
if [ -n "$curl" ]; then
  get() { curl -sSL --retry 4 --retry-delay 2 -o "$2" -w '%{http_code}' "$1"; }
  newest() { curl -sSI --retry 4 --retry-delay 2 -o /dev/null -w '%{redirect_url}' "$releases/latest"; }
elif have wget; then
  # GNU's and the one of busybox have only these options in common; -T too, but the busybox of Debian 12
  # crashes on it. Both say with -S what the server answered, one answer for each redirect they follow.
  get() {
    ended=0
    LC_ALL=C wget -S -O "$2" "$1" 2>"$work/wget.log" </dev/null || ended=$?
    code=$(awk '$1 ~ /^HTTP\// { code = $2 } END { print code }' "$work/wget.log")
    # No answer, or one that broke off.
    if [ -z "$code" ] || { [ "$code" = 200 ] && [ "$ended" != 0 ]; }; then
      tail -n 2 "$work/wget.log" >&2
      return 1
    fi
    printf '%s' "$code"
  }
  newest() {
    get "$releases/latest" /dev/null >/dev/null || return 1
    awk 'tolower($1) == "location:" && $2 ~ /\/tag\// { to = $2 } END { print to }' "$work/wget.log"
  }
else
  fail "curl or wget is needed to download the release"
fi
[ -z "${DAE_RELEASES:-}" ] || say "Using a release source other than GitHub's: $releases"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "this script is for Linux and macOS; on Windows run install.ps1 (see the README)" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "there is no build for $(uname -m); build it with --from-source" ;;
esac
# A shell under Rosetta calls an Apple processor x86_64.
if [ "$os" = darwin ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then arch=arm64; fi
asset="daedalus-cli-$os-$arch.tar.gz"

if [ -z "$tag" ]; then
  location=$(newest) || fail "could not reach $releases"
  case "$location" in
    */tag/*) tag=${location##*/} ;;
    *) fail "found no release at $releases" ;;
  esac
fi
printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$' || fail "$tag is not a tag such as v0.26.0"
base="$releases/download/$tag"

# fetch <name>: into $work. It says whether the file is missing or the network failed.
fetch() {
  code=$(get "$base/$1" "$work/$1") ||
    fail "could not download $1; check the network and run the installer again"
  [ "$code" = 200 ] || fail "$tag has no $1 (the server answered $code); nothing was installed"
}

if have sha256sum; then
  sha256() { sha256sum | cut -d' ' -f1; }
  sha512() { sha512sum | cut -d' ' -f1; }
else
  sha256() { shasum -a 256 | cut -d' ' -f1; }
  sha512() { shasum -a 512 | cut -d' ' -f1; }
fi

# verify <key>: the check of an Ed25519 signature (RFC 8032, section 5.1.7) in plain arithmetic, as
# awk does it, which is on every system. Nothing else is: OpenSSL can do it since 3.0 only, macOS has
# a LibreSSL that cannot, and Alpine and the small images of the others have none. Nothing here is
# secret, so it need not run in constant time. It takes from a tenth of a second to some two.
verify() {
  # Both are "Ed", the key's id and what follows. Printed: the key, the halves R and S of the
  # signature, all in hexadecimal, and R and the key once more as printf takes bytes.
  # shellcheck disable=SC2046 # the words are wanted
  set -- $(LC_ALL=C awk -v key="$1" -v sig="$(cat "$work/sig.b64")" '
    function hex(text,   i, v, out) {
      for (i = 1; i <= length(text); i++) {
        v = v * 64 + index("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/", substr(text, i, 1)) - 1
        if (i % 4 == 0) { out = out sprintf("%02x%02x%02x", int(v / 65536), int(v / 256) % 256, v % 256); v = 0 }
      }
      return out
    }
    function bytes(digits,   i, out) {
      for (i = 1; i < length(digits); i += 2)
        out = out sprintf("\\0%03o", 16 * index("123456789abcdef", substr(digits, i, 1)) + index("123456789abcdef", substr(digits, i + 1, 1)))
      return out
    }
    BEGIN {
      if (length(key) != 56 || length(sig) != 100 || key !~ /^[A-Za-z0-9+\/]+$/ || sig !~ /^[A-Za-z0-9+\/]+=$/) exit 1
      # The last byte of the group belongs to the padding.
      sub(/=$/, "A", sig)
      key = hex(key); sig = hex(sig)
      if (substr(key, 1, 4) != "4564" || substr(key, 1, 20) != substr(sig, 1, 20)) exit 1
      key = substr(key, 21)
      print key, substr(sig, 21, 64), substr(sig, 85, 64), bytes(substr(sig, 21, 64) key)
    }')
  [ $# = 4 ] || return 1
  hash=$({ printf '%b' "$4" && cat "$work/message"; } | sha512)
  [ ${#hash} = 128 ] || return 1
  # An awk that fails, or is not one, must not pass for an answer: both its word and its status count.
  said=$(LC_ALL=C awk -v key="$1" -v r="$2" -v s="$3" -v hash="$hash" '
    function load(at, hex,   i, k, v, have) {
      have = 0
      for (i = 1; i <= length(hex); i++) {
        v += (index("0123456789abcdef", substr(hex, i % 2 ? i + 1 : i - 1, 1)) - 1) * TWO[have]
        have += 4
        if (have >= 17) { N[at + k++] = v % 131072; v = int(v / 131072); have -= 17 }
      }
      return v
    }
    # o = a + by * b. Four times the prime keeps every limb above nothing, for a b that is not itself such
    # a difference, and all sums of products below 2^53, up to where awk counts exactly.
    function mix(o, a, b, by,   k) {
      for (k = 0; k < 15; k++) N[o + k] = N[a + k] + by * N[b + k] + (by < 0 ? 4 * N[P + k] : 0)
    }
    # 2^255 is 19 modulo the prime, so what goes over the end comes back nineteenfold.
    function mul(o, a, b,   i, k, c, high) {
      for (k = 0; k < 15; k++) {
        c = high = 0
        for (i = 0; i <= k; i++) c += N[a + i] * N[b + k - i]
        for (; i < 15; i++) high += N[a + i] * N[b + 15 + k - i]
        T[k] = c + 19 * high
      }
      for (i = 0; i < 2; i++) {
        for (c = k = 0; k < 15; k++) { c += T[k]; T[k] = c % 131072; c = int(c / 131072) }
        T[0] += 19 * c
      }
      for (k = 0; k < 15; k++) N[o + k] = T[k]
    }
    # The one value below the prime.
    function settle(a,   k, c) {
      mul(a, a, ONE)
      for (c = 19; k < 15; k++) c = int((c + N[a + k]) / 131072)
      c *= 19
      for (k = 0; k < 15; k++) { c += N[a + k]; N[a + k] = c % 131072; c = int(c / 131072) }
    }
    # a to the power written as 250 ones and the tail, in binary.
    function power(o, a, tail,   i) {
      mix(o, a, ZERO, 1)
      for (i = 1; i < 250 + length(tail); i++) {
        mul(o, o, o)
        if (i < 250 || substr(tail, i - 249, 1) == 1) mul(o, o, a)
      }
    }
    function less(a, b,   k) {
      for (k = 14; k > 0 && N[a + k] == N[b + k]; k--);
      return N[a + k] < N[b + k]
    }
    # Points are x, y, z, t with X/Z, Y/Z and T/Z = x * y.
    function add(o, p, q) {
      mix(A, p + 15, p, -1); mix(B, q + 15, q, -1); mul(A, A, B)
      mix(B, p + 15, p, 1); mix(C, q + 15, q, 1); mul(B, B, C)
      mul(C, p + 45, q + 45); mul(C, C, D); mix(C, C, C, 1)
      mul(E, p + 30, q + 30); mix(E, E, E, 1)
      mix(F, B, A, -1); mix(G, E, C, -1); mix(H, E, C, 1); mix(I, B, A, 1)
      mul(o, F, G); mul(o + 15, H, I); mul(o + 30, G, H); mul(o + 45, F, I)
    }
    function bit(a, i) { return int(N[a + int(i / 17)] / TWO[i % 17]) % 2 }
    BEGIN {
      ZERO = 0; ONE = 15; P = 30; L = 45; D = 60; ROOT = 75
      A = 90; B = 105; C = 120; E = 135; F = 150; G = 165; H = 180; I = 195
      S = 210; K = 225; R = 240; V = 255; U = 270; W = 285
      BASE = 300; KEY = 360; BOTH = 420; SUM = 480
      for (i = 0; i < 540; i++) N[i] = 0
      for (TWO[0] = 1; i < 561; i++) TWO[i - 539] = 2 * TWO[i - 540]
      N[ONE] = 1
      load(P, "edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f")
      load(L, "edd3f55c1a631258d69cf7a2def9de1400000000000000000000000000000010")
      load(D, "a3785913ca4deb75abd841414d0a700098e879777940c78c73fe6f2bee6c0352")
      load(ROOT, "b0a00e4a271beec478e42fad0618432fa7d7fb3d99004d2b0bdfc14f8024832b")
      load(BASE, "1ad5258f602d56c9b2a7259560c72c695cdcd6fd31e2a4c0fe536ecdd3366921")
      load(BASE + 15, "5866666666666666666666666666666666666666666666666666666666666666")
      N[BASE + 30] = 1; mul(BASE + 45, BASE, BASE + 15)
      if (load(S, s) || !less(S, L)) exit 1
      # The hash modulo the order, bit by bit.
      for (i = 128; i > 0; i--) {
        v = index("0123456789abcdef", substr(hash, i % 2 ? i + 1 : i - 1, 1)) - 1
        for (j = 8; j >= 1; j /= 2) {
          c = int(v / j) % 2
          for (k = 0; k < 15; k++) { c += 2 * N[K + k]; N[K + k] = c % 131072; c = int(c / 131072) }
          if (!less(K, L)) for (c = k = 0; k < 15; k++) {
            c += N[K + k] - N[L + k] + 131072; N[K + k] = c % 131072; c = int(c / 131072) - 1
          }
        }
      }
      # The key as a point, and that point negated.
      odd = load(KEY + 15, key)
      mul(U, KEY + 15, KEY + 15); mul(V, U, D); mix(V, V, ONE, 1); mix(U, U, ONE, -1); mul(U, U, ONE)
      mul(W, V, V); mul(W, W, V); mul(KEY, W, U); mul(W, W, KEY); mul(W, W, V); power(A, W, "01"); mul(KEY, KEY, A)
      mul(W, KEY, KEY); mul(W, W, V); mix(W, W, U, -1); settle(W)
      if (less(ZERO, W)) mul(KEY, KEY, ROOT)
      settle(KEY)
      if (N[KEY] % 2 == odd) mix(KEY, ZERO, KEY, -1)
      N[KEY + 30] = 1; mul(KEY + 45, KEY, KEY + 15)
      # S times the base point less the hash times the key has to be R, written as R is.
      add(BOTH, BASE, KEY)
      N[SUM + 15] = N[SUM + 30] = 1
      for (i = 252; i >= 0; i--) {
        add(SUM, SUM, SUM)
        c = bit(S, i) + 2 * bit(K, i)
        if (c) add(SUM, SUM, c == 1 ? BASE : c == 2 ? KEY : BOTH)
      }
      power(W, SUM + 30, "01011")
      mul(SUM, SUM, W); settle(SUM); mul(SUM + 15, SUM + 15, W); settle(SUM + 15)
      odd = load(R, r)
      if (N[SUM] % 2 != odd || less(R, SUM + 15) || less(SUM + 15, R)) exit 1
      print "valid"
    }') || return 1
  [ "$said" = valid ]
}

# verify_release: SHA256SUMS.sig must be a signature by one of release_keys over
# "daedalus-release <tag>\n" and SHA256SUMS.
verify_release() {
  printf 'daedalus-release %s\n' "$tag" >"$work/message"
  cat "$work/SHA256SUMS" >>"$work/message"
  # The first line that is not the untrusted comment, and only that one: minisign follows it with a
  # trusted comment and a second signature, which are not this signature.
  awk '!/^untrusted comment:/ && NF { print; exit }' "$work/SHA256SUMS.sig" | tr -d ' \r\n' >"$work/sig.b64"
  for key in $release_keys; do
    if verify "$key"; then
      say "The signature is the project's, for $tag."
      return 0
    fi
  done
  fail "SHA256SUMS.sig is not the project's signature for $tag; nothing was installed"
}

say "Downloading $asset of $tag..."
fetch SHA256SUMS
fetch SHA256SUMS.sig
fetch "$asset"
say "Release key fingerprint (SHA-256 of the key line): $(printf '%s' "$release_keys" | sha256)"
verify_release
expected=$(awk -v name="$asset" '$2 == name || $2 == "*" name { print $1; exit }' "$work/SHA256SUMS")
[ -n "$expected" ] || fail "SHA256SUMS does not name $asset; nothing was installed"
[ "$(sha256 <"$work/$asset")" = "$expected" ] || fail "the download does not match its checksum; nothing was installed"

unpack "$work/$asset"
place "$work/unpacked" "$asset"
