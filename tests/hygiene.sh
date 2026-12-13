#!/bin/bash
# Public-repository hygiene: fails when a file that would be committed contains
# a private address, a lab host name or something that looks like a credential.
#
# The patterns are written with bracket tricks so this file does not trip
# over itself and does not itself spell out any lab detail.
set -uo pipefail
# shellcheck source=tests/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
cd "$ROOT" || exit 2

files=()
while IFS= read -r -d '' f; do files+=("$f"); done < <(git ls-files -z --cached --others --exclude-standard)
[ "${#files[@]}" -gt 0 ] || { echo "no files to scan (is this a Git work tree?)" >&2; exit 2; }

scan() { # <description> <extended regex> [grep flags]
  local desc=$1 re=$2 hits
  shift 2
  hits=$(grep -IHnE "$@" -- "$re" "${files[@]}" 2>/dev/null || true)
  if [ -z "$hits" ]; then
    pass "no $desc"
  else
    fail "found $desc:"
    printf '%s\n' "$hits" >&2
  fi
}

# Private and link-local IPv4 addresses (RFC 1918, 169.254/16). The one
# exception is 10.0.0.x, the neutral example network used in docs and tests.
scan "private IPv4 addresses" '(^|[^0-9.])(10\.([1-9][0-9]{0,2}\.[0-9]{1,3}|0\.[1-9][0-9]{0,2})\.[0-9]{1,3}|192\.168\.[0-9]{1,3}\.[0-9]{1,3}|172\.(1[6-9]|2[0-9]|3[01])\.[0-9]{1,3}\.[0-9]{1,3}|169\.254\.[0-9]{1,3}\.[0-9]{1,3})([^0-9]|$)'
# Lab host and project names (case-sensitive, whole words where it matters).
scan "lab host names" '\b(d[a]emon[0-9]|[s]tarlight|[o]pnsense|mos-dev[0-9]+|[d]evpool|[f]edlab|[l]xctest[0-9]+|[h]omelab)\b' -w
scan "internal DNS suffixes" '\.(home|lan|internal)(:[0-9]+)?(/|[[:space:]]|$)'
# Credentials: PEM private keys, bearer values, common token prefixes.
scan "private key material" '-----BEGIN [A-Z ]*PRIVATE KEY-----'
scan "token-looking strings" '(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,})'
scan "hard-coded bearer tokens" 'Bearer [A-Za-z0-9._-]{24,}'

# Identifiers. A UUID here is a made-up sample value: it starts with
# 00000000-0000-, or it is listed in tests/sample-ids.txt. An ID read from a
# real server (a node ID, a workload ID) does not belong in this repository;
# a new sample value is added to that list on purpose.
idfiles=()
for f in "${files[@]}"; do
  case "$f" in page/package-lock.json|tests/sample-ids.txt) ;; *) idfiles+=("$f") ;; esac
done
uuid='[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}'
unknown=$(grep -IhoE -- "$uuid" "${idfiles[@]}" 2>/dev/null | sort -u | grep -v '^00000000-0000-' | grep -vxFf tests/sample-ids.txt || true)
if [ -z "$unknown" ]; then
  pass "no identifier outside the sample list"
else
  fail "found identifiers that are not sample values (see tests/sample-ids.txt):"
  grep -IHnE -- "$(printf '%s' "$unknown" | paste -sd'|')" "${idfiles[@]}" >&2
fi

finish
