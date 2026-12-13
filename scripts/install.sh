#!/bin/sh
# Install delegate and connect it to Claude Desktop.
#   1. builds and installs ~/.local/bin/delegate
#   2. turns on Code Mode in ~/.claude/settings.json (env)
#   3. adds mcpServers.delegate to Claude Desktop's config
# Every config it touches is copied to ~/.claude/backups/<name>.<time>.bak first.
set -eu

cd "$(dirname "$0")/.."
BIN="$HOME/.local/bin/delegate"
SETTINGS="$HOME/.claude/settings.json"
DESKTOP="$HOME/Library/Application Support/Claude/claude_desktop_config.json"
BACKUPS="$HOME/.claude/backups"
TS=$(date +%Y%m%d-%H%M%S)

command -v go >/dev/null || { echo "go is required" >&2; exit 1; }
command -v python3 >/dev/null || { echo "python3 is required" >&2; exit 1; }
if ! command -v hc >/dev/null && [ ! -x "$HOME/.local/bin/hc" ]; then
  echo "Herdr Core (hc) was not found: install Herdr from https://herdr.dev/core/ first" >&2
  exit 1
fi

make install

mkdir -p "$BACKUPS"
backup() { [ -f "$1" ] && cp -p "$1" "$BACKUPS/$(basename "$1").$TS.bak" && echo "backup: $BACKUPS/$(basename "$1").$TS.bak"; return 0; }

backup "$SETTINGS"
python3 - "$SETTINGS" <<'EOF'
import json, os, sys
p = sys.argv[1]
d = json.load(open(p)) if os.path.exists(p) else {}
d.setdefault("env", {})["CLAUDE_CODE_EXPERIMENTAL_CODE_MODE"] = "1"
os.makedirs(os.path.dirname(p), exist_ok=True)
tmp = p + ".tmp"
open(tmp, "w").write(json.dumps(d, indent=2, ensure_ascii=False) + "\n")
os.replace(tmp, p)
print("settings.json: env.CLAUDE_CODE_EXPERIMENTAL_CODE_MODE = 1")
EOF

backup "$DESKTOP"
python3 - "$DESKTOP" "$BIN" <<'EOF'
import json, os, sys
p, binary = sys.argv[1], sys.argv[2]
d = json.load(open(p)) if os.path.exists(p) else {}
d.setdefault("mcpServers", {})["delegate"] = {"command": binary, "args": []}
os.makedirs(os.path.dirname(p), exist_ok=True)
tmp = p + ".tmp"
open(tmp, "w").write(json.dumps(d, indent=2, ensure_ascii=False))
os.replace(tmp, p)
print("claude_desktop_config.json: mcpServers.delegate ->", binary)
EOF

echo
echo "Done. Quit Claude Desktop completely (Cmd+Q) and open it again."
