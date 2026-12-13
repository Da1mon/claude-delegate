#!/bin/sh
# Test the delegate install on a clean macOS VM (Tart, Apple Silicon only).
#
#   scripts/vm-test/up.sh                 # prerelease from the staging branch, VM window shown
#   scripts/vm-test/up.sh --channel main  # the latest stable release, as users get it
#   scripts/vm-test/down.sh               # delete the test VMs, the base VM and the image cache
#
# Steps: install Tart if missing, pull a clean macOS image once (~25 GB download,
# ~28 GB on disk), clone a throwaway VM from it, boot it, install Claude Code, Herdr
# Core and Claude Desktop inside, run delegate's install.sh, check `delegate doctor`
# and an MCP handshake, then wait for you to sign in to Claude Desktop and Claude
# Code in the VM window and run a real task through a worker.
#
# Flags:
#   --name NAME        test VM name (default delegate-test); must start with delegate-test
#   --channel C        staging (default: staging install.sh with --prerelease) or main
#   --version vX.Y.Z   install this delegate release (passed to install.sh)
#   --image REF        base image (default ghcr.io/cirruslabs/macos-tahoe-vanilla:26.6.2)
#   --headless         no VM window (sign-in is then impossible; the worker test is skipped)
#   --no-login         stop after the automatic checks, do not wait for sign-in
#   --reuse            keep an existing VM with this name instead of recreating it
#   --local-build      after install.sh, replace the binary with one built from this checkout
set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

NAME=delegate-test CHANNEL=staging VERSION="" IMAGE=$DEFAULT_IMAGE HEADLESS=0 LOGIN=1 REUSE=0 LOCAL=0
while [ $# -gt 0 ]; do
  case $1 in
    --name) NAME=${2:?}; shift ;;
    --channel) CHANNEL=${2:?}; shift ;;
    --version) VERSION=${2:?}; shift ;;
    --image) IMAGE=${2:?}; shift ;;
    --headless) HEADLESS=1 ;;
    --no-login) LOGIN=0 ;;
    --reuse) REUSE=1 ;;
    --local-build) LOCAL=1 ;;
    -h|--help) sed -n '2,25p' "$0"; exit 0 ;;
    *) die "unknown flag: $1" ;;
  esac
  shift
done
case $NAME in delegate-test*) ;; *) die "--name must start with delegate-test (down.sh deletes by that prefix)" ;; esac
case $CHANNEL in staging|main) ;; *) die "--channel is staging or main" ;; esac
[ "$(uname -s)/$(uname -m)" = Darwin/arm64 ] || die "Tart needs a Mac with Apple Silicon"
command -v python3 >/dev/null || die "python3 is needed on this Mac for the MCP checks"

# 1. Tart.
if ! command -v tart >/dev/null; then
  command -v brew >/dev/null || die "install Homebrew (https://brew.sh) or Tart (https://tart.run) first"
  step "Installing Tart with Homebrew (tap openai/tools; its softnet formula must be trusted)"
  brew trust --formula openai/tools/softnet 2>/dev/null || true
  brew install openai/tools/tart
fi
say "Tart $(tart --version)"

# 2. Base VM, pulled once.
if ! tart list --source local --quiet | grep -qx "$BASE"; then
  avail=$(df -g "$HOME" | awk 'NR==2 {print $4}')
  [ "$avail" -ge 60 ] || die "need about 60 GB free for the image, have ${avail} GB"
  step "Pulling $IMAGE as $BASE (about 25 GB, once)"
  tart clone "$IMAGE" "$BASE"
fi

# 3. Throwaway VM.
if tart list --source local --quiet | grep -qx "$NAME"; then
  if [ "$REUSE" = 1 ]; then
    say "Reusing $NAME"
  else
    step "Deleting the old $NAME"
    tart stop "$NAME" >/dev/null 2>&1 || true
    tart delete "$NAME"
  fi
fi
if ! tart list --source local --quiet | grep -qx "$NAME"; then
  step "Cloning $BASE to $NAME"
  tart clone "$BASE" "$NAME"
  tart set "$NAME" --cpu 4 --memory 8192
fi
if ! tart ip "$NAME" >/dev/null 2>&1; then
  step "Booting $NAME"
  mkdir -p "$STATE"
  if [ "$HEADLESS" = 1 ]; then g=--no-graphics; else g=""; fi
  # shellcheck disable=SC2086
  nohup tart run $g "$NAME" >"$STATE/$NAME.run.log" 2>&1 &
fi
vm_wait_ssh "$NAME"
say "VM $NAME is up at $(tart ip "$NAME")"

# 4. Prerequisites inside the VM.
step "Installing Claude Code (claude.ai/install.sh)"
vssh "$NAME" 'curl -fsSL https://claude.ai/install.sh | bash >/tmp/claude-install.log 2>&1 || { tail -20 /tmp/claude-install.log; exit 1; }; ~/.local/bin/claude --version'

step "Installing Herdr Core (releases.herdr.dev/core/install.sh)"
vssh "$NAME" 'curl -fsSL https://releases.herdr.dev/core/install.sh | sh >/tmp/hc-install.log 2>&1 || { tail -20 /tmp/hc-install.log; exit 1; }; ~/.local/bin/hc --version'
# Start the core from the VM's desktop session, as the Herdr app or a Terminal would
# on a real Mac. A core started over SSH lives in the SSH security session: workers
# it spawns cannot read the login keychain, so Claude Code there loses the sign-in.
vssh "$NAME" '~/.local/bin/hc server stop >/dev/null 2>&1 || true
printf "#!/bin/sh\\n~/.local/bin/hc server start\\nexit\\n" >~/hc-start.command && chmod +x ~/hc-start.command
open ~/hc-start.command
for i in $(seq 1 30); do ~/.local/bin/hc server status >/dev/null 2>&1 && exit 0; sleep 1; done
echo "Herdr Core did not start"; exit 1'

step "Installing Claude Desktop (official zip, sha256 from the Homebrew cask)"
cask=$(curl -fsSL https://formulae.brew.sh/api/cask/claude.json)
url=$(printf '%s' "$cask" | python3 -c 'import json,sys; print(json.load(sys.stdin)["url"])')
sum=$(printf '%s' "$cask" | python3 -c 'import json,sys; print(json.load(sys.stdin)["sha256"])')
case $url in https://downloads.claude.ai/*) ;; *) die "unexpected Claude Desktop URL: $url" ;; esac
vssh "$NAME" "set -e; [ -d /Applications/Claude.app ] && exit 0; d=\$(mktemp -d); curl -fsSL -o \$d/c.zip '$url'; echo \"$sum  \$d/c.zip\" | shasum -a 256 -c >/dev/null; ditto -x -k \$d/c.zip /Applications; rm -rf \$d"
vssh "$NAME" 'codesign --verify --deep --strict /Applications/Claude.app && echo "Claude Desktop $(defaults read /Applications/Claude.app/Contents/Info CFBundleShortVersionString), signature ok"'

# Open Desktop once so its config already exists, as on a real user's Mac: the
# installer then edits a file Desktop wrote and has to back it up.
vssh "$NAME" 'open /Applications/Claude.app; f="$HOME/Library/Application Support/Claude/claude_desktop_config.json"; for i in $(seq 1 60); do [ -f "$f" ] && exit 0; sleep 1; done; echo "Claude Desktop did not create its config"; exit 1'

# 5. delegate, the way the README tells users to install it.
if [ "$CHANNEL" = staging ]; then flags="--prerelease"; else flags=""; fi
[ -z "$VERSION" ] || flags="$flags --version $VERSION"
raw="https://raw.githubusercontent.com/$REPO/$CHANNEL/install.sh"
step "delegate install.sh --dry-run $flags"
vssh "$NAME" "curl -fsSL $raw | sh -s -- --dry-run $flags"
step "delegate install.sh --yes $flags"
vssh "$NAME" "curl -fsSL $raw | sh -s -- --yes $flags"

if [ "$LOCAL" = 1 ]; then
  step "Replacing the installed binary with a build of this checkout"
  root=$(cd "$HERE/../.." && pwd)
  mkdir -p "$STATE"
  (cd "$root" && GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -o "$STATE/delegate" ./cmd/delegate)
  # shellcheck disable=SC2046
  $(vssh_argv "$NAME") 'cat >~/.local/bin/delegate.new && chmod 755 ~/.local/bin/delegate.new && mv -f ~/.local/bin/delegate.new ~/.local/bin/delegate && ~/.local/bin/delegate version' <"$STATE/delegate"
fi

# 6. Checks that need no sign-in.
FAIL=0
check() { if "$@"; then pass "$CHECK"; else fail "$CHECK"; FAIL=1; fi; }
CHECK="doctor: no FAIL lines"
check vssh "$NAME" '~/.local/bin/delegate doctor | tee /dev/stderr | grep -q "^\[FAIL" && exit 1 || exit 0'
CHECK="Desktop config has mcpServers.delegate"
check vssh "$NAME" 'plutil -extract mcpServers.delegate.command raw -o - "$HOME/Library/Application Support/Claude/claude_desktop_config.json"'
CHECK="Desktop config was backed up"
check vssh "$NAME" 'ls ~/.claude/backups/claude_desktop_config.json.*.bak'
CHECK="Code Mode on in ~/.claude/settings.json"
check vssh "$NAME" 'plutil -extract env.CLAUDE_CODE_EXPERIMENTAL_CODE_MODE raw -o - ~/.claude/settings.json | grep -qx 1'
CHECK="MCP handshake with Desktop's environment, 7 tools"
check python3 "$HERE/mcp_probe.py" handshake -- $(vssh_argv "$NAME") "$DESKTOP_ENV"' ~/.local/bin/delegate'

step "Restarting Claude Desktop so it loads delegate"
vssh "$NAME" 'osascript -e "quit app \"Claude\"" >/dev/null 2>&1; sleep 3; open /Applications/Claude.app'
CHECK="Desktop config still has delegate after Desktop quit"
check vssh "$NAME" 'sleep 5; plutil -extract mcpServers.delegate json -o - "$HOME/Library/Application Support/Claude/claude_desktop_config.json" >/dev/null'

if [ "$HEADLESS" = 1 ] || [ "$LOGIN" = 0 ] || ! (: </dev/tty) 2>/dev/null; then
  summary
  exit $FAIL
fi

# 7. Sign-in, by hand.
cat <<EOF

==> Sign in, in the VM window:
    1. Claude Desktop: sign in to your account.
    2. Terminal in the VM: run ~/.local/bin/claude, sign in with /login, then /exit.
    Nothing types passwords for you. Press Enter here when both are done.
EOF
read -r _ </dev/tty

# 8. Checks that need sign-in.
CHECK="Claude Desktop started delegate (mcp-server-delegate.log)"
check vssh "$NAME" 'for i in $(seq 1 60); do grep -qs "Server started and connected successfully\|initialize" ~/Library/Logs/Claude/mcp-server-delegate.log && exit 0; sleep 2; done; tail -20 ~/Library/Logs/Claude/mcp.log; exit 1'
CHECK="Worker: start_worker, send_task, wait, stop_worker"
vssh "$NAME" 'mkdir -p ~/vm-test-project && echo "hello from the VM" > ~/vm-test-project/README.txt'
check python3 "$HERE/mcp_probe.py" worker /Users/admin/vm-test-project -- $(vssh_argv "$NAME") "$DESKTOP_ENV"' ~/.local/bin/delegate'

summary
say "The VM stays up for manual testing: in Claude Desktop ask it to start a worker in ~/vm-test-project."
say "Delete everything with scripts/vm-test/down.sh"
exit $FAIL
