#!/bin/sh
# Prints the version of both programs: the one number, engine/Cargo.toml's. A release is that number
# with a v before it as a tag.
set -eu
sed -n '/^\[workspace\.package\]/,/^\[workspace\.dep/s/^version = "\(.*\)"$/\1/p' "$(dirname "$0")/../engine/Cargo.toml"
