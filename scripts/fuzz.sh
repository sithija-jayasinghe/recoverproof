#!/usr/bin/env bash
# Runs every Go fuzz test in the module for a while (go test alone only
# runs their seeds). Usage: scripts/fuzz.sh [time per test, default 30s]
set -euo pipefail

fuzztime="${1:-30s}"
cd "$(dirname "$0")/.."
# Without a limit, making an archive smaller can take all of the time.
for pkg in $(go list ./...); do
  for target in $(go test -list '^Fuzz' "$pkg" | grep '^Fuzz' || true); do
    echo "fuzz $pkg $target"
    go test "$pkg" -run '^$' -fuzz "^${target}\$" -fuzztime "$fuzztime" -fuzzminimizetime 5x
  done
done
