# Shared helpers for up.sh and down.sh. Sourced, not run.
# shellcheck shell=sh

REPO=Da1mon/claude-delegate
BASE=${DELEGATE_VM_BASE:-clean-macos}
DEFAULT_IMAGE=ghcr.io/cirruslabs/macos-tahoe-vanilla:26.6.2
STATE=$HOME/.cache/delegate-vm-test
KEY=$STATE/id_ed25519
# What Claude Desktop gives an MCP server: a bare PATH, no shell profile.
DESKTOP_ENV='env -i HOME=/Users/admin PATH=/usr/bin:/bin:/usr/sbin:/sbin'

say() { printf '%s\n' "$*"; }
step() { printf '\n==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
RESULTS=""
pass() { RESULTS="$RESULTS
[pass] $*"; printf '[pass] %s\n' "$*"; }
fail() { RESULTS="$RESULTS
[FAIL] $*"; printf '[FAIL] %s\n' "$*"; }
summary() { printf '\n==> Results%s\n' "$RESULTS"; }

# ssh arguments for a VM, one per line-free word (paths here have no spaces).
vssh_argv() {
  printf '%s ' ssh -i "$KEY" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
    -o ConnectTimeout=5 -o LogLevel=ERROR -o BatchMode=yes "admin@$(tart ip "$1")"
}
vssh() { # name command
  n=$1; shift
  # shellcheck disable=SC2046
  $(vssh_argv "$n") "$@" </dev/null
}

# Wait for SSH, then put our key into the VM using the image's admin/admin login,
# so nothing else (sshpass) is needed.
vm_wait_ssh() {
  mkdir -p "$STATE"
  [ -f "$KEY" ] || ssh-keygen -q -t ed25519 -N "" -C delegate-vm-test -f "$KEY"
  tart ip --wait 180 "$1" >/dev/null || die "$1 got no IP address"
  i=0
  while ! vssh "$1" true 2>/dev/null; do
    printf '#!/bin/sh\necho admin\n' >"$STATE/askpass" && chmod 700 "$STATE/askpass"
    SSH_ASKPASS=$STATE/askpass SSH_ASKPASS_REQUIRE=force DISPLAY=none \
      ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 \
      -o LogLevel=ERROR "admin@$(tart ip "$1")" \
      'mkdir -p ~/.ssh && chmod 700 ~/.ssh && cat >>~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys' \
      <"$KEY.pub" 2>/dev/null || true
    i=$((i + 1)); [ $i -lt 60 ] || die "SSH to $1 did not come up"
    sleep 3
  done
}
