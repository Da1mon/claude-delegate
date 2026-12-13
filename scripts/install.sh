#!/bin/sh
# Build delegate from this checkout, install it to ~/.local/bin/delegate and
# connect it to Claude Desktop. Takes the flags of `delegate setup`
# (--dry-run, --yes, --no-code-mode). To install a prebuilt release instead,
# use ../install.sh.
set -eu
cd "$(dirname "$0")/.."
command -v go >/dev/null || { echo "go is required to build from source; use install.sh for a prebuilt release" >&2; exit 1; }
make install
BIN="${PREFIX:-$HOME/.local}/bin/delegate"
"$BIN" setup --binary "$BIN" "$@"
echo
"$BIN" doctor || true
