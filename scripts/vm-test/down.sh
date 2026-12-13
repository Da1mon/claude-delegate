#!/bin/sh
# Delete what up.sh made.
#
#   scripts/vm-test/down.sh                # test VMs, the base VM, the image cache, the SSH key
#   scripts/vm-test/down.sh --keep-image   # only the test VMs (next up.sh needs no download)
#   scripts/vm-test/down.sh --remove-tart  # everything above, then uninstall Tart too
#
# Test VMs are the local VMs whose name starts with delegate-test.
set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

KEEP=0 TART=0
while [ $# -gt 0 ]; do
  case $1 in
    --keep-image) KEEP=1 ;;
    --remove-tart) TART=1 ;;
    -h|--help) sed -n '2,8p' "$0"; exit 0 ;;
    *) die "unknown flag: $1" ;;
  esac
  shift
done

if ! command -v tart >/dev/null; then
  say "Tart is not installed: nothing to delete"
  rm -rf "$STATE"
  exit 0
fi

before=$(df -g "$HOME" | awk 'NR==2 {print $4}')
for vm in $(tart list --source local --quiet | grep '^delegate-test' || true); do
  tart stop "$vm" >/dev/null 2>&1 || true
  tart delete "$vm" && say "deleted VM $vm"
done

if [ "$KEEP" = 0 ]; then
  if tart list --source local --quiet | grep -qx "$BASE"; then
    tart stop "$BASE" >/dev/null 2>&1 || true
    tart delete "$BASE" && say "deleted VM $BASE"
  fi
  tart prune --entries=caches --older-than=0 && say "pruned Tart's image cache"
  rm -rf "$STATE" && say "deleted $STATE"
fi

if [ "$TART" = 1 ]; then
  if [ "$(tart list --quiet | wc -l)" -gt 0 ]; then
    say "Tart still has other VMs or images, keeping Tart:"; tart list
  else
    brew uninstall openai/tools/tart openai/tools/softnet 2>/dev/null || brew uninstall openai/tools/tart
    brew untap openai/tools 2>/dev/null || true
    rm -rf "$HOME/.tart"
    say "uninstalled Tart"
  fi
fi

after=$(df -g "$HOME" | awk 'NR==2 {print $4}')
say "Free space: ${before} GB -> ${after} GB"
