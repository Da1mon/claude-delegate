#!/bin/sh
# Sandbox test: install delegate with install.sh into a throwaway HOME and run
# the whole flow against a private Herdr Core and a fake claude. Your real
# configs, your Herdr Core and your Claude login are not touched, and no
# model or API key is used.
#
#   scripts/sandbox-test.sh          build the release archives, then test
#   scripts/sandbox-test.sh --keep   keep the sandbox folder for a look
#
# Checks, in order:
#   1. install.sh --dry-run changes nothing;
#   2. install.sh --yes installs the binary, adds delegate to Claude Desktop's
#      config and Code Mode to ~/.claude/settings.json, keeps what was there,
#      and backs up both files;
#   3. a second install changes nothing and makes no new backups;
#   4. delegate doctor passes;
#   5. MCP handshake, the tool list, start_worker -> send_task -> wait ->
#      get_result, a permission prompt with respond, a menu that strict
#      respond refuses to answer "yes", the context size and its limit, an
#      interim answer and the final one through the `delegate wait` command,
#      a hung worker reported stalled, a read-only worker with an effort
#      level and its hook, stop_worker (go test -tags sandbox ./e2e);
#   6. install.sh --uninstall restores both files and deletes the binary, and
#      the backups hold the original files.
#
# Needs: go, hc (Herdr Core) on PATH or in ~/.local/bin, python3.
set -eu

KEEP=0
[ "${1:-}" = "--keep" ] && KEEP=1
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

say() { printf '\n==> %s\n' "$*"; }
die() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

HC=$(command -v hc || true)
[ -n "$HC" ] || HC=$HOME/.local/bin/hc
[ -x "$HC" ] || die "hc (Herdr Core) not found"
command -v python3 >/dev/null || die "python3 is needed for the JSON checks"

# Keep Go's caches when HOME moves.
GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE) GOPATH=$(go env GOPATH)
export GOCACHE GOMODCACHE GOPATH

SANDBOX=$(cd "$(mktemp -d "${TMPDIR:-/tmp}/delegate-sandbox.XXXXXX")" && pwd -P)
# Herdr Core's socket path must stay under ~100 bytes, so its state lives in
# a short folder of its own.
STATE=$(mktemp -d /tmp/dlg.XXXXXX)
cleanup() {
  XDG_STATE_HOME=$STATE HOME=$SANDBOX "$HC" server stop >/dev/null 2>&1 || true
  rm -rf "$STATE"
  if [ "$KEEP" = 1 ]; then echo "sandbox kept: $SANDBOX"; else rm -rf "$SANDBOX"; fi
}
trap cleanup EXIT INT TERM

say "Building release archives and the fake claude"
./scripts/build-release.sh sandbox-test >/dev/null
mkdir -p "$SANDBOX/fake"
go build -o "$SANDBOX/fake/claude" ./e2e/fakeclaude
FAKE=$SANDBOX/fake/claude

# From here on everything runs as a fresh user.
export HOME="$SANDBOX/home" XDG_STATE_HOME="$STATE" XDG_CONFIG_HOME="$SANDBOX/home/.config"
export DELEGATE_HC_BIN="$HC" DELEGATE_RELEASE_URL="file://$ROOT/dist"
unset CLAUDE_CONFIG_DIR DELEGATE_STATE_DIR DELEGATE_INSTALL_DIR || true
mkdir -p "$HOME"
BIN=$HOME/.local/bin/delegate
SETTINGS=$HOME/.claude/settings.json
case $(uname -s) in
  Darwin) DESKTOP="$HOME/Library/Application Support/Claude" ;;
  *) DESKTOP="$XDG_CONFIG_HOME/Claude" ;;
esac
CONFIG=$DESKTOP/claude_desktop_config.json

# A user who already has Claude Desktop with another MCP server and some
# Claude Code settings.
mkdir -p "$DESKTOP" "$HOME/.claude" "$SANDBOX/orig"
cat >"$CONFIG" <<'EOF'
{
  "mcpServers": {
    "other": { "command": "/usr/bin/true", "args": ["--flag"] }
  },
  "preferences": { "sidebarMode": "chat" }
}
EOF
cat >"$SETTINGS" <<'EOF'
{
  "model": "opus",
  "env": { "FOO": "bar" }
}
EOF
cp "$CONFIG" "$SANDBOX/orig/config.json"
cp "$SETTINGS" "$SANDBOX/orig/settings.json"

# json FILE EXPR: print a Python expression over the parsed file `d`.
json() { python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$1" "$2"; }
same_json() { python3 -I -c 'import json,sys; sys.exit(json.load(open(sys.argv[1])) != json.load(open(sys.argv[2])))' "$1" "$2"; }
expect() { # what got want
  [ "$2" = "$3" ] || die "$1: got '$2', want '$3'"
  echo "ok: $1"
}
count_backups() { find "$HOME/.claude/backups" -type f 2>/dev/null | wc -l | tr -d ' '; }

say "1. install.sh --dry-run changes nothing"
sh ./install.sh --dry-run
cmp -s "$CONFIG" "$SANDBOX/orig/config.json" || die "dry run changed $CONFIG"
cmp -s "$SETTINGS" "$SANDBOX/orig/settings.json" || die "dry run changed $SETTINGS"
[ ! -e "$BIN" ] || die "dry run installed $BIN"
expect "backups after dry run" "$(count_backups)" 0

say "2. install.sh --yes"
sh ./install.sh --yes
[ -x "$BIN" ] || die "$BIN was not installed"
expect "version" "$("$BIN" version)" sandbox-test
expect "delegate command" "$(json "$CONFIG" "d['mcpServers']['delegate']['command']")" "$BIN"
expect "other server kept" "$(json "$CONFIG" "d['mcpServers']['other']['args']")" "['--flag']"
expect "preferences kept" "$(json "$CONFIG" "d['preferences']['sidebarMode']")" chat
expect "Code Mode on" "$(json "$SETTINGS" "d['env']['CLAUDE_CODE_EXPERIMENTAL_CODE_MODE']")" 1
expect "settings kept" "$(json "$SETTINGS" "(d['model'], d['env']['FOO'])")" "('opus', 'bar')"
expect "backups after install" "$(count_backups)" 2
cp "$CONFIG" "$SANDBOX/installed-config.json"
cp "$SETTINGS" "$SANDBOX/installed-settings.json"

say "3. A second install changes nothing"
sh ./install.sh --yes
cmp -s "$CONFIG" "$SANDBOX/installed-config.json" || die "second install changed $CONFIG"
cmp -s "$SETTINGS" "$SANDBOX/installed-settings.json" || die "second install changed $SETTINGS"
expect "backups after second install" "$(count_backups)" 2

say "4. delegate doctor"
DELEGATE_CLAUDE_BIN=$FAKE "$BIN" doctor || die "doctor reported a failure"

# The real Claude Code, if this machine has it (CI installs it): doctor must
# accept its version too.
if command -v claude >/dev/null 2>&1; then
  say "4b. delegate doctor with the real claude ($(command -v claude))"
  "$BIN" doctor || die "doctor rejected the real Claude Code"
fi

say "5. MCP flow with the fake claude"
DELEGATE_BIN=$BIN DELEGATE_CLAUDE_BIN=$FAKE FAKE_CLAUDE_DELAY=${FAKE_CLAUDE_DELAY:-1s} \
  go test -tags sandbox -count=1 -timeout 10m -run TestSandboxFlow -v ./e2e/

say "6. install.sh --uninstall restores the files"
sh ./install.sh --uninstall --yes
[ ! -e "$BIN" ] || die "$BIN is still there"
same_json "$CONFIG" "$SANDBOX/orig/config.json" || die "$CONFIG differs from the original after uninstall"
same_json "$SETTINGS" "$SANDBOX/orig/settings.json" || die "$SETTINGS differs from the original after uninstall"
echo "ok: both files match the originals"
for f in claude_desktop_config.json settings.json; do
  orig=$SANDBOX/orig/config.json; [ "$f" = settings.json ] && orig=$SANDBOX/orig/settings.json
  first=$(find "$HOME/.claude/backups" -name "$f.*" -type f | sort | head -n 1)
  [ -n "$first" ] || die "no backup of $f"
  cmp -s "$first" "$orig" || die "the first backup of $f is not the original file"
  echo "ok: backup $(basename "$first") is the original"
done

say "All sandbox checks passed"
