#!/bin/sh
# Install delegate from the latest GitHub release and connect it to Claude Desktop.
#
#   curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh -s -- --dry-run
#
# Flags:
#   --dry-run        download and verify, check prerequisites, show the config diff; change nothing
#   --yes            apply the config changes without asking (needed when there is no terminal)
#   --version vX.Y.Z install that release instead of the latest
#   --prerelease     install the newest release, pre-releases included (test builds)
#   --no-code-mode   do not turn on Code Mode in ~/.claude/settings.json
#   --uninstall      remove delegate from Claude Desktop's config and delete the binary
#
# The binary goes to ~/.local/bin/delegate (set DELEGATE_INSTALL_DIR to change).
# Every config file is backed up to ~/.claude/backups/ before it changes.
set -eu

REPO=Da1mon/claude-delegate
INSTALL_DIR=${DELEGATE_INSTALL_DIR:-$HOME/.local/bin}
DEST=$INSTALL_DIR/delegate

usage() {
  cat <<'USAGE'
Install delegate from GitHub releases and connect it to Claude Desktop.

  curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh -s -- [flags]

  --dry-run        download and verify, check prerequisites, show the config diff; change nothing
  --yes            apply the config changes without asking (needed when there is no terminal)
  --version vX.Y.Z install that release instead of the latest
  --prerelease     install the newest release, pre-releases included (test builds)
  --no-code-mode   do not turn on Code Mode in ~/.claude/settings.json
  --uninstall      remove delegate from Claude Desktop's config and delete the binary

The binary goes to ~/.local/bin/delegate (DELEGATE_INSTALL_DIR changes it).
Config files are backed up to ~/.claude/backups/ before they change.
To check a download's build provenance: gh attestation verify <archive> -R Da1mon/claude-delegate
USAGE
}

DRY=0 YES=0 VERSION="" PRE=0 UNINSTALL=0 SETUP_FLAGS=""
while [ $# -gt 0 ]; do
  case $1 in
    --dry-run) DRY=1 ;;
    --yes|-y) YES=1 ;;
    --version) VERSION=${2:?--version needs a tag, e.g. v0.2.0}; shift ;;
    --prerelease) PRE=1 ;;
    --no-code-mode) SETUP_FLAGS="$SETUP_FLAGS --no-code-mode" ;;
    --uninstall) UNINSTALL=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown flag: $1" >&2; exit 2 ;;
  esac
  shift
done

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

# Run delegate with the terminal as stdin when there is one, so it can ask y/N
# even under `curl | sh`.
run_delegate() {
  if [ "$YES" = 0 ] && [ "$DRY" = 0 ] && (: </dev/tty) 2>/dev/null; then
    "$@" </dev/tty
  else
    "$@"
  fi
}

if [ "$UNINSTALL" = 1 ]; then
  [ -x "$DEST" ] || die "$DEST not found"
  flags=""; [ "$YES" = 1 ] && flags="--yes"; [ "$DRY" = 1 ] && flags="--dry-run"
  # shellcheck disable=SC2086
  run_delegate "$DEST" uninstall $flags
  [ "$DRY" = 1 ] || { rm -f "$DEST" && say "deleted: $DEST"; }
  exit 0
fi

case $(uname -s) in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) die "unsupported OS $(uname -s); on Windows use install.ps1" ;;
esac
case $(uname -m) in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64) arch=amd64 ;;
  *) die "unsupported CPU $(uname -m)" ;;
esac
# A shell under Rosetta reports x86_64 on Apple Silicon: prefer the native build.
if [ "$os" = darwin ] && [ "$arch" = amd64 ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ]; then
  arch=arm64
fi
ASSET=delegate_${os}_${arch}.tar.gz
say "Platform: $os/$arch"

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT INT TERM

fetch() { # url file
  if command -v curl >/dev/null 2>&1; then curl -fsSL -o "$2" "$1"; else wget -q -O "$2" "$1"; fi
}

if [ "$PRE" = 1 ] && [ -z "$VERSION" ]; then
  fetch "https://api.github.com/repos/$REPO/releases?per_page=1" "$TMP/releases.json" ||
    die "could not list releases"
  VERSION=$(sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' "$TMP/releases.json" | head -n 1)
  [ -n "$VERSION" ] || die "no releases found"
fi

download() {
  if [ -n "${DELEGATE_RELEASE_URL:-}" ]; then # a mirror, or file:// for testing
    base=$DELEGATE_RELEASE_URL
  elif [ -n "$VERSION" ]; then
    base="https://github.com/$REPO/releases/download/$VERSION"
  else
    base="https://github.com/$REPO/releases/latest/download"
  fi
  fetch "$base/$ASSET" "$TMP/$ASSET" && fetch "$base/checksums.txt" "$TMP/checksums.txt"
}
say "Downloading $ASSET ${VERSION:-(latest release)} from github.com/$REPO"
download || die "download failed: check your connection and that the release exists (https://github.com/$REPO/releases)"

want=$(awk -v f="$ASSET" '$2 == f {print $1}' "$TMP/checksums.txt")
[ -n "$want" ] || die "$ASSET is not listed in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$TMP/$ASSET" | awk '{print $1}')
else
  got=$(shasum -a 256 "$TMP/$ASSET" | awk '{print $1}')
fi
[ "$want" = "$got" ] || die "checksum mismatch for $ASSET (want $want, got $got)"
say "Checksum OK ($got)"

mkdir -p "$TMP/x"
tar -xzf "$TMP/$ASSET" -C "$TMP/x"
NEW="$TMP/x/delegate"
[ -x "$NEW" ] || die "the archive has no delegate binary"
say "Version: $("$NEW" version)"

if [ "$DRY" = 1 ]; then
  say ""
  say "Dry run: would install the binary to $DEST"
  # shellcheck disable=SC2086
  "$NEW" setup --dry-run --binary "$DEST" $SETUP_FLAGS
  say ""
  "$NEW" doctor --binary "$DEST" || true
  exit 0
fi

mkdir -p "$INSTALL_DIR"
cp "$NEW" "$DEST.new" && chmod 0755 "$DEST.new" && mv -f "$DEST.new" "$DEST"
say "Installed: $DEST"
case ":$PATH:" in *":$INSTALL_DIR:"*) ;; *) say "note: $INSTALL_DIR is not in your PATH (Claude Desktop does not need it)";; esac
say ""

flags=$SETUP_FLAGS; [ "$YES" = 1 ] && flags="$flags --yes"
# shellcheck disable=SC2086
run_delegate "$DEST" setup $flags
say ""
"$DEST" doctor || true
