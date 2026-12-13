#!/bin/sh
# Remove delegate from Claude Desktop's config (and Code Mode from
# ~/.claude/settings.json unless --keep-code-mode), then delete the binary.
# Takes the flags of `delegate uninstall` (--dry-run, --yes, --keep-code-mode).
set -eu
BIN="${PREFIX:-$HOME/.local}/bin/delegate"
[ -x "$BIN" ] || { echo "$BIN not found" >&2; exit 1; }
"$BIN" uninstall "$@"
case " $* " in *" --dry-run "*) exit 0 ;; esac
rm -f "$BIN" && echo "deleted: $BIN"
