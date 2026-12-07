#!/usr/bin/env bash
# shellcheck disable=SC2016  # single-quoted bash -c bodies are intentional here
# The supported MOS versions are one line in SUPPORTED_MOS, and four files
# must agree with it (OL-038). This test checks the real files, then adds a
# version to a copy and checks that every place follows and still works.
# Offline, no root; the real files are never written.
set -u
cd "$(dirname "$0")/.." || exit 1
ROOT=$PWD
T=$(mktemp -d "${NC_TEST_TMP:-${TMPDIR:-/tmp}}/ncsm.XXXXXX") || exit 1
trap 'rm -rf "$T"' EXIT
FAILED=0
pass() { echo "  ok    $1"; }
fail() {
  echo "  FAIL  $1"
  FAILED=1
}
TOOL=$ROOT/tools/supported-mos.py
FILES="SUPPORTED_MOS functions agent/internal/mos/mos.go tools/preflight.sh packaging/windows/install.sh.in"

echo "== the real files"
if python3 -I -B "$TOOL" check >/dev/null; then pass "every place agrees with SUPPORTED_MOS"; else fail "the places differ; run: make supported-mos"; fi
before=$(for f in $FILES; do sha256sum "$f"; done)

echo "== a version added to a copy"
for f in $FILES; do
  mkdir -p "$T/$(dirname "$f")"
  cp "$f" "$T/$f"
done
current=$(tr -d '\n' <SUPPORTED_MOS)
echo "$current 0.7.0-beta 0.7.1-stable" >"$T/SUPPORTED_MOS"
if python3 -I -B "$TOOL" check --root "$T" >/dev/null 2>&1; then fail "a list that the files do not follow passed the check"; else pass "the check fails while the files are behind"; fi
if python3 -I -B "$TOOL" write --root "$T" >/dev/null && python3 -I -B "$TOOL" check --root "$T" >/dev/null; then
  pass "the four files were rewritten and agree"
else
  fail "rewriting the copy"
fi
changed=0
for f in $FILES; do
  [ "$f" = SUPPORTED_MOS ] && continue
  n=$(diff "$f" "$T/$f" | grep -c '^>')
  case $f in
    tools/preflight.sh) want=2 ;;
    *) want=1 ;;
  esac
  [ "$n" = "$want" ] || { fail "$f: $n lines changed, expected $want"; changed=1; }
done
[ "$changed" = 0 ] && pass "only the version lines changed"

# The hooks: the list, and the gate itself for an old, a new and an unknown version.
got=$(env -i PATH="$PATH" bash --norc --noprofile -c '. "$1"; nodecontrol_supported_mos' _ "$T/functions")
if [ "$got" = "$current 0.7.0-beta 0.7.1-stable" ]; then pass "functions lists the new versions"; else fail "functions lists: $got"; fi
gate() { # <json> -> exit status of the start gate
  printf '%s\n' "$1" >"$T/release.json"
  env -i PATH="$PATH" NODECONTROL_MOS_RELEASE="$T/release.json" bash --norc --noprofile -c '. "$1"; nodecontrol_check_mos' _ "$T/functions" 2>/dev/null
}
if gate '{"mos":{"version":"0.7.1","channel":"stable"}}'; then pass "the gate lets an added version through"; else fail "the gate refuses an added version"; fi
if gate '{"mos":{"version":"0.7.0","channel":"beta.2"}}'; then pass "the gate lets an added beta through"; else fail "the gate refuses an added beta"; fi
if gate '{"mos":{"version":"0.6.3","channel":"stable"}}'; then pass "the gate still lets the first version through"; else fail "the gate refuses the first version"; fi
if gate '{"mos":{"version":"0.7.0","channel":"stable"}}'; then fail "the gate lets 0.7.0-stable through; only 0.7.0-beta was added"; else pass "the gate refuses a version that was not added"; fi
if gate '{"mos":{"version":"0.7.2","channel":"stable"}}'; then fail "the gate lets an unknown version through"; else pass "the gate refuses an unknown version"; fi

# The installer's check, run with jq as the installer runs it.
if bash -n "$T/tools/preflight.sh"; then pass "preflight.sh still parses"; else fail "preflight.sh does not parse"; fi
if bash -n "$T/packaging/windows/install.sh.in"; then pass "install.sh.in still parses"; else fail "install.sh.in does not parse"; fi
if command -v jq >/dev/null 2>&1; then
  expr=$(sed -n "s/^jq -e '\(.*\)' \/etc\/mos-release\.json .*/\1/p" "$T/packaging/windows/install.sh.in")
  accepts() { printf '%s\n' "$1" | jq -e "$expr" >/dev/null 2>&1; }
  if accepts '{"mos":{"version":"0.7.1","channel":"stable"}}'; then pass "the installer accepts an added version"; else fail "the installer refuses an added version"; fi
  if accepts '{"version":"0.7.0","channel":"beta.2"}'; then pass "the installer accepts an added beta, flat layout"; else fail "the installer refuses an added beta"; fi
  if accepts '{"version":"0.6.4-stable"}'; then pass "the installer accepts a version that carries its channel"; else fail "the installer refuses 0.6.4-stable"; fi
  if accepts '{"mos":{"version":"0.7.0","channel":"stable"}}'; then fail "the installer accepts 0.7.0-stable; only 0.7.0-beta was added"; else pass "the installer refuses a version that was not added"; fi
  if accepts '{"mos":{"version":"0.7.1","channel":"beta"}}'; then fail "the installer accepts 0.7.1-beta; only 0.7.1-stable was added"; else pass "the installer keeps version and channel together"; fi
else
  echo "  skip  jq is not installed: the installer's expression was not run"
fi
if grep -q '^var supportedVersions = \[\]string{.*"0.7.0-beta", "0.7.1-stable"}$' "$T/agent/internal/mos/mos.go"; then pass "the agent's list has the new versions"; else fail "the agent's list"; fi
if grep -q 'supports .*0.7.0-beta and 0.7.1-stable only' "$T/tools/preflight.sh"; then pass "preflight.sh names the new versions"; else fail "preflight.sh message"; fi

echo "== bad lists are refused"
for bad in '' '0.6.3-stable 0.6.3-stable' '0.6.3' 'latest' '0.6.3-stable; rm -rf x' "$(printf '0.6.3-stable\n0.6.4-stable')"; do
  printf '%s\n' "$bad" >"$T/SUPPORTED_MOS"
  if python3 -I -B "$TOOL" write --root "$T" >/dev/null 2>&1; then fail "accepted the list: $bad"; else pass "refused: $(printf '%s' "${bad:-an empty list}" | tr '\n' '/')"; fi
done

after=$(for f in $FILES; do sha256sum "$f"; done)
if [ "$before" = "$after" ]; then pass "the real files were not written"; else fail "the test changed a real file"; fi

if [ "$FAILED" = 0 ]; then echo "all checks passed"; else echo "FAILED"; fi
exit "$FAILED"
