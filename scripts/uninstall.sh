#!/bin/sh
# Undo install.sh: remove mcpServers.delegate from Claude Desktop's config,
# remove the Code Mode variable from ~/.claude/settings.json (pass --keep-code-mode
# to leave it), and delete ~/.local/bin/delegate and its state folder.
# Configs are backed up to ~/.claude/backups first. Workers still running in
# Herdr are not touched: stop them with stop_worker or `hc kill`.
set -eu

KEEP_CODE_MODE=0
[ "${1:-}" = "--keep-code-mode" ] && KEEP_CODE_MODE=1

SETTINGS="$HOME/.claude/settings.json"
DESKTOP="$HOME/Library/Application Support/Claude/claude_desktop_config.json"
BACKUPS="$HOME/.claude/backups"
TS=$(date +%Y%m%d-%H%M%S)
mkdir -p "$BACKUPS"

if [ -f "$DESKTOP" ]; then
  cp -p "$DESKTOP" "$BACKUPS/claude_desktop_config.json.$TS.bak"
  python3 - "$DESKTOP" <<'EOF'
import json, os, sys
p = sys.argv[1]
d = json.load(open(p))
servers = d.get("mcpServers", {})
servers.pop("delegate", None)
if not servers:
    d.pop("mcpServers", None)
tmp = p + ".tmp"
open(tmp, "w").write(json.dumps(d, indent=2, ensure_ascii=False))
os.replace(tmp, p)
print("claude_desktop_config.json: mcpServers.delegate removed")
EOF
fi

if [ "$KEEP_CODE_MODE" = 0 ] && [ -f "$SETTINGS" ]; then
  cp -p "$SETTINGS" "$BACKUPS/settings.json.$TS.bak"
  python3 - "$SETTINGS" <<'EOF'
import json, os, sys
p = sys.argv[1]
d = json.load(open(p))
env = d.get("env", {})
env.pop("CLAUDE_CODE_EXPERIMENTAL_CODE_MODE", None)
if not env:
    d.pop("env", None)
tmp = p + ".tmp"
open(tmp, "w").write(json.dumps(d, indent=2, ensure_ascii=False) + "\n")
os.replace(tmp, p)
print("settings.json: CLAUDE_CODE_EXPERIMENTAL_CODE_MODE removed")
EOF
fi

for f in "$HOME/.local/bin/delegate" \
         "$HOME/.local/state/claude-delegate/workers.json" \
         "$HOME/.local/state/claude-delegate/workers.json.lock"; do
  [ -e "$f" ] && unlink "$f" && echo "deleted: $f"
done
[ -d "$HOME/.local/state/claude-delegate" ] && rmdir "$HOME/.local/state/claude-delegate" 2>/dev/null || true

echo
echo "Done. Quit Claude Desktop completely (Cmd+Q) and open it again."
