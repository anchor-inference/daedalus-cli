#!/bin/sh
# Installs dae: the client daedalus-cli, its engine dae-engine beside it, and the name dae, a link to
# the client.
#
#   install.sh                          the newest release
#   install.sh --tag v0.26.0            that release
#   install.sh --from-source            build the checkout this script is in
#   install.sh <folder or .tar.gz>      programs already built or downloaded
#   PREFIX=/usr/local/bin install.sh    another folder than ~/.local/bin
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
dest=${PREFIX:-"$HOME/.local/bin"}

say() { printf '%s\n' "$*"; }
fail() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }
have() { command -v "$1" >/dev/null 2>&1; }

usage() {
  say "usage: install.sh [--tag vX.Y.Z | --from-source | <folder or .tar.gz with both programs>]" >&2
  exit 2
}

mode=release
tag=""
src=""
while [ $# -gt 0 ]; do
  case "$1" in
    --from-source) mode=source ;;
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

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 130' INT TERM

# place <folder>: the one step every way in ends with. Each program is copied beside the old one and
# renamed over it, so one that is running keeps its own file. The client goes last: it is what people
# start, and it refuses an engine that is not its own.
place() {
  for program in dae-engine daedalus-cli; do
    if [ ! -f "$1/$program" ] || [ -L "$1/$program" ]; then
      fail "there is no $program in $2; nothing was installed"
    fi
  done
  # A build for another system fails here and not after it has replaced one that works.
  chmod 0755 "$1/dae-engine" "$1/daedalus-cli" 2>/dev/null || true
  engine=$("$1/dae-engine" --version) || fail "dae-engine does not start on this machine; nothing was installed"
  client=$("$1/daedalus-cli" --version) || fail "daedalus-cli does not start on this machine; nothing was installed"
  [ "${engine#dae-engine }" = "${client#dae }" ] || fail "the two programs are of different versions ($engine, $client); nothing was installed"
  mkdir -p "$dest"
  for program in dae-engine daedalus-cli; do
    cp "$1/$program" "$dest/.$program.new"
    chmod 0755 "$dest/.$program.new"
    mv -f "$dest/.$program.new" "$dest/$program"
  done
  ln -sf daedalus-cli "$dest/dae"
  say "Installed $client: dae, daedalus-cli and dae-engine in $dest"
  case ":$PATH:" in
    *":$dest:"*) ;;
    *) say "$dest is not on your PATH yet. Add this line to your shell's profile:"
       say "  export PATH=\"$dest:\$PATH\"" ;;
  esac
}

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

have curl || fail "curl is needed to download the release"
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
  # GitHub answers releases/latest with a redirect to the newest release's page, whose last part is
  # the tag. The API would say the same in JSON, sixty times an hour for everyone behind one address.
  location=$(curl -sSI --retry 4 --retry-delay 2 -o /dev/null -w '%{http_code} %{redirect_url}' "$releases/latest") ||
    fail "could not reach $releases"
  case "$location" in
    *" "*/tag/*) tag=${location##*/} ;;
    *) fail "found no release at $releases (it answered ${location%% *})" ;;
  esac
fi
printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$' || fail "$tag is not a tag such as v0.26.0"
base="$releases/download/$tag"

# fetch <name>: into $work. It says whether the file is missing or the network failed.
fetch() {
  code=$(curl -sSL --retry 4 --retry-delay 2 -o "$work/$1" -w '%{http_code}' "$base/$1") ||
    fail "could not download $1; check the network and run the installer again"
  [ "$code" = 200 ] || fail "$tag has no $1 (the server answered $code); nothing was installed"
}

# verify_openssl: OpenSSL 3 does the Ed25519 check. Older ones, and the LibreSSL of macOS, cannot.
verify_openssl() {
  openssl base64 -d -A -in "$work/sig.b64" -out "$work/sig.raw" 2>/dev/null || return 1
  [ "$(wc -c <"$work/sig.raw" | tr -d ' ')" = 74 ] || return 1
  printf '%s' "$1" | openssl base64 -d -A -out "$work/key.raw" 2>/dev/null || return 1
  [ "$(wc -c <"$work/key.raw" | tr -d ' ')" = 42 ] || return 1
  # "Ed" and the key's id come first in both.
  [ "$(dd if="$work/sig.raw" bs=1 count=10 2>/dev/null | od -An -tx1)" = "$(dd if="$work/key.raw" bs=1 count=10 2>/dev/null | od -An -tx1)" ] || return 1
  dd if="$work/sig.raw" bs=1 skip=10 of="$work/sig.bin" 2>/dev/null
  # The DER prefix of an Ed25519 public key, then its 32 bytes.
  printf '\060\052\060\005\006\003\053\145\160\003\041\000' >"$work/key.der"
  dd if="$work/key.raw" bs=1 skip=10 2>/dev/null >>"$work/key.der"
  openssl pkeyutl -verify -pubin -keyform DER -inkey "$work/key.der" -rawin -in "$work/message" -sigfile "$work/sig.bin" >/dev/null 2>&1
}

# verify_perl: the same check (RFC 8032, section 5.1.7) in plain arithmetic, for macOS, which ships
# Perl but no program that verifies Ed25519, and for distributions still on OpenSSL 1.1. Nothing here
# is secret, so it need not run in constant time. It takes a few seconds.
verify_perl() {
  perl - "$1" "$work/sig.b64" "$work/message" <<'PERL'
use strict;
use warnings;
use Math::BigInt;
use Digest::SHA qw(sha512);
use MIME::Base64;
sub slurp { open my $f, '<:raw', $_[0] or exit 1; local $/; return <$f> }
sub big { Math::BigInt->new(@_) }
sub little { Math::BigInt->from_hex(unpack 'H*', reverse $_[0]) }
my ($key, $sig) = (decode_base64($ARGV[0]), decode_base64(slurp($ARGV[1])));
exit 1 unless length $key == 42 && length $sig == 74 && substr($key, 0, 10) eq substr($sig, 0, 10) && substr($key, 0, 2) eq 'Ed';
($key, $sig) = (substr($key, 10), substr($sig, 10));
my $p = big(2)->bpow(255)->bsub(19);
my $order = big(2)->bpow(252)->badd('27742317777372353535851937790883648493');
sub mul { ($_[0] * $_[1]) % $p }
sub inverse { $_[0]->copy->bmodpow($p - 2, $p) }
my $d = mul($p - 121665, inverse(big(121666)));
# A point from its 32 bytes, as x, y, z, t with x = X/Z, y = Y/Z, x*y = T/Z; nothing if it is none.
sub point {
  my $y = little($_[0]);
  my $odd = $y >= big(2)->bpow(255) ? 1 : 0;
  $y -= big(2)->bpow(255) if $odd;
  return if $y >= $p;
  my $square = mul(mul($y, $y) - 1, inverse(mul($d, mul($y, $y)) + 1));
  my $x = $square->copy->bmodpow(($p + 3) / 8, $p);
  $x = mul($x, big(2)->bmodpow(($p - 1) / 4, $p)) if mul($x, $x) != $square;
  return if mul($x, $x) != $square || $x->is_zero && $odd;
  $x = $p - $x if ($x->is_odd ? 1 : 0) != $odd;
  return [$x, $y, big(1), mul($x, $y)];
}
sub add {
  my ($q, $r) = @_;
  my $a = mul($q->[1] - $q->[0], $r->[1] - $r->[0]);
  my $b = mul($q->[1] + $q->[0], $r->[1] + $r->[0]);
  my $c = mul(2 * $d, mul($q->[3], $r->[3]));
  my $e = mul(2 * $q->[2], $r->[2]);
  my ($f, $g, $h, $i) = ($b - $a, $e - $c, $e + $c, $b + $a);
  return [mul($f, $g), mul($h, $i), mul($g, $h), mul($f, $i)];
}
sub multiple {
  my ($bits, $q) = (substr($_[0]->as_bin, 2), $_[1]);
  my $sum = [big(0), big(1), big(1), big(0)];
  for my $bit (split //, $bits) {
    $sum = add($sum, $sum);
    $sum = add($sum, $q) if $bit;
  }
  return $sum;
}
my ($r, $s) = (substr($sig, 0, 32), little(substr($sig, 32)));
my ($a, $big_r) = (point($key), point($r));
my $base = point(pack 'H*', '58' . '66' x 31);
exit 1 unless $a && $big_r && $s < $order;
my $left = multiple($s, $base);
my $right = add($big_r, multiple(little(sha512($r . $key . slurp($ARGV[2]))) % $order, $a));
exit 1 if mul($left->[0], $right->[2]) != mul($right->[0], $left->[2]);
exit 1 if mul($left->[1], $right->[2]) != mul($right->[1], $left->[2]);
exit 0;
PERL
}

# verify_release: SHA256SUMS.sig must be a signature by one of release_keys over
# "daedalus-release <tag>\n" and SHA256SUMS.
verify_release() {
  printf 'daedalus-release %s\n' "$tag" >"$work/message"
  cat "$work/SHA256SUMS" >>"$work/message"
  # The first line that is not the untrusted comment, and only that one: minisign follows it with a
  # trusted comment and a second signature, which are not this signature.
  awk '!/^untrusted comment:/ && NF { print; exit }' "$work/SHA256SUMS.sig" | tr -d ' \r\n' >"$work/sig.b64"
  case "$(openssl version 2>/dev/null || true)" in
    "OpenSSL "[3-9].*) with=verify_openssl ;;
    *)
      perl -MMath::BigInt -MDigest::SHA -MMIME::Base64 -e 'Math::BigInt->new(2)->as_bin eq "0b10" or exit 1' >/dev/null 2>&1 ||
        fail "checking the release's signature needs OpenSSL 3 or Perl with its standard modules. Install one and run this again: the package openssl (apt, dnf or apk), or where that is still 1.x, perl (apt) or perl-core (dnf or yum). Nothing was installed"
      with=verify_perl
      ;;
  esac
  for key in $release_keys; do
    if "$with" "$key"; then
      say "The signature is the project's, for $tag."
      return 0
    fi
  done
  fail "SHA256SUMS.sig is not the project's signature for $tag; nothing was installed"
}

if have sha256sum; then sha256() { sha256sum "$@" | cut -d' ' -f1; }; else sha256() { shasum -a 256 "$@" | cut -d' ' -f1; }; fi

say "Downloading $asset of $tag..."
fetch SHA256SUMS
fetch SHA256SUMS.sig
fetch "$asset"
say "Release key fingerprint (SHA-256 of the key line): $(printf '%s' "$release_keys" | sha256)"
verify_release
expected=$(awk -v name="$asset" '$2 == name || $2 == "*" name { print $1; exit }' "$work/SHA256SUMS")
[ -n "$expected" ] || fail "SHA256SUMS does not name $asset; nothing was installed"
[ "$(sha256 "$work/$asset")" = "$expected" ] || fail "the download does not match its checksum; nothing was installed"

unpack "$work/$asset"
place "$work/unpacked" "$asset"
