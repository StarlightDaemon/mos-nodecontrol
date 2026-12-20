#!/bin/bash
# Builds the release files twice from the same source and compares them
# (`make reproducible`, OL-021). The second build starts from nothing: the
# built agent, the built page and dist/ are removed first. Passes when every
# file in dist/ has the same SHA-256 both times. Go's and npm's download and
# compile caches in .cache/ are kept, as a second build on any machine has
# them.
#
# What this shows: on one machine, with one toolchain, the build does not
# depend on the time, on the order files are read in, or on what an earlier
# build left behind. It does not show that another machine or another
# toolchain version gives the same bytes.
#
# Environment: ARCH (default amd64). Needs what `make package` needs.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"
ARCH=${ARCH:-amd64}

mkdir -p .cache
OUT=$(mktemp -d "$ROOT/.cache/repro.XXXXXX")
trap 'rm -rf "$OUT"' EXIT

# Only amd64 has a one-command installer. Cross-builds still compare the
# package, checksum and side-load archive on both passes.
targets=(package)
if [[ $ARCH == amd64 ]]; then targets+=(installer); fi

for n in 1 2; do
  rm -rf agent/bin page/dist dist
  if ! make --no-print-directory "${targets[@]}" ARCH="$ARCH" >"$OUT/build$n.log" 2>&1; then
    echo "build $n failed:" >&2
    tail -n 30 "$OUT/build$n.log" >&2
    exit 1
  fi
  (cd dist && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) >"$OUT/sums$n"
  cp dist/SHA256SUMS "$OUT/listed$n"
  # A pause, so that a build that writes the current time cannot pass by
  # running twice within one second.
  [ "$n" = 2 ] || sleep 2
done

if ! [ -s "$OUT/sums1" ]; then
  echo "the build wrote no files to dist/" >&2
  exit 1
fi
if ! diff "$OUT/sums1" "$OUT/sums2" >"$OUT/diff" || ! cmp -s "$OUT/listed1" "$OUT/listed2"; then
  echo "NOT reproducible: these files differ between two builds of the same source" >&2
  sed -n 's/^[<>] [0-9a-f]*  \(.*\)$/  \1/p' "$OUT/diff" | sort -u >&2
  exit 1
fi
count=$(wc -l <"$OUT/sums1")
echo "ok   reproducible: $count files in dist/ are identical in two builds from nothing ($ARCH)"
sed 's/^/     /' "$OUT/sums1"
