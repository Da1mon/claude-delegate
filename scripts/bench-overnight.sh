#!/bin/sh
# Overnight token benchmark for delegate (see bench/README.md).
# Usage: scripts/bench-overnight.sh [-start-at 01:00] [other `bench run` flags]
# Keeps the Mac awake with caffeinate; keep it on power with the lid open.
# Rerun the same command with the same OUT to resume after an interruption.
set -eu
cd "$(dirname "$0")/.."
OUT=${OUT:-$HOME/delegate-bench/night-$(date +%Y%m%d)}
mkdir -p "$OUT/bin"
go build -o "$OUT/bin/bench" ./bench/cmd/bench
echo "results: $OUT (log: $OUT/run.log)"
caffeinate -dimsu "$OUT/bin/bench" run -out "$OUT" "$@" 2>&1 | tee -a "$OUT/run.log"
