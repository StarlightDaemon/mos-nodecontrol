#!/bin/bash
# shellcheck disable=SC2034  # variables here are used by the scripts that source this file
# Shared helpers for the shell tests. Source this file; do not run it.

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
ARCH=${ARCH:-amd64}
FAILS=0

pass() { printf 'ok   %s\n' "$*"; }
fail() {
  printf 'FAIL %s\n' "$*" >&2
  FAILS=$((FAILS + 1))
}

# check "description" command [args...]: passes when the command succeeds.
check() {
  local desc=$1
  shift
  if "$@"; then pass "$desc"; else fail "$desc"; fi
}

# A fresh, short-named directory under NC_TEST_TMP (inside the working tree),
# never the system temp directory. Short, because Unix socket paths are
# limited to about 108 bytes.
new_tmp() {
  local base=${NC_TEST_TMP:-$ROOT/.tmp}
  mkdir -p "$base"
  mktemp -d "$base/s.XXXXXX"
}

finish() {
  if [ "$FAILS" -ne 0 ]; then
    echo "$FAILS check(s) failed" >&2
    exit 1
  fi
  echo "all checks passed"
}
