#!/bin/sh
set -eu
cd "$(dirname "$0")"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT HUP INT TERM
env -i PATH="$PATH" HOME="$scratch" TMPDIR="$scratch" node pilot.mjs
