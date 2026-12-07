#!/usr/bin/env bash
# shellcheck disable=SC2016  # single-quoted bash -c bodies are intentional here
# Reading /etc/mos-release.json without jq (OL-022). The reader in `functions`
# must give the answer jq gives, or refuse; it must never give another version.
# Offline, no root: every file is in a temporary folder.
set -u
cd "$(dirname "$0")/.." || exit 1
FUNCS=$PWD/functions
T=$(mktemp -d "${NC_TEST_TMP:-${TMPDIR:-/tmp}}/ncrf.XXXXXX") || exit 1
trap 'rm -rf "$T"' EXIT
FAILED=0
pass() { echo "  ok    $1"; }
fail() {
  echo "  FAIL  $1"
  FAILED=1
}
BASH_BIN=$(command -v bash)
NOJQ=$T/nojq
mkdir -p "$NOJQ"
RELEASE=$T/release.json
version_with() { # <PATH> -> the version, or nothing when refused
  env -i PATH="$1" NODECONTROL_MOS_RELEASE="$RELEASE" \
    "$BASH_BIN" --norc --noprofile -c '. "$1"; nodecontrol_mos_version' _ "$FUNCS" 2>/dev/null
}
if env -i PATH="$NOJQ" "$BASH_BIN" --norc --noprofile -c 'command -v jq' >/dev/null 2>&1; then
  fail "the no-jq PATH still finds jq"
fi
HAVE_JQ=0
command -v jq >/dev/null 2>&1 && HAVE_JQ=1

# same <description> <json> <expected>: without jq the answer is <expected>,
# and jq, when this machine has it, gives the same.
same() {
  local got
  printf '%s\n' "$2" >"$RELEASE"
  got=$(version_with "$NOJQ") || got=""
  if [ "$got" = "$3" ]; then pass "$1"; else fail "$1: without jq got '$got', want '$3'"; fi
  if [ "$HAVE_JQ" = 1 ]; then
    got=$(version_with "$PATH") || got=""
    if [ "$got" = "$3" ]; then pass "$1 (jq agrees)"; else fail "$1: jq gives '$got', the test expects '$3'"; fi
  fi
}
# refused <description> <json>: without jq there is no answer at all.
refused() {
  local got
  printf '%s\n' "$2" >"$RELEASE"
  if got=$(version_with "$NOJQ") && [ -n "$got" ]; then
    fail "$1: without jq got '$got', want a refusal"
  else
    pass "$1"
  fi
}

echo "== the same answer as jq"
same "the file MOS 0.6.4 writes" '{"mos":{"version":"0.6.4","build":"20261205-0830","channel":"stable","frontend":"0.1.350"},"base":[]}' "0.6.4-stable"
same "other version keys before the MOS one, on one line" '{"base":[{"name":"kernel","version":"6.12.1","channel":"lts"}],"mos":{"version":"0.6.4","channel":"stable"}}' "0.6.4-stable"
same "other version keys after the MOS one" '{"mos":{"version":"0.6.4","channel":"stable"},"base":[{"version":"9.9.9","channel":"beta"}],"extra":{"version":"1.2.3"}}' "0.6.4-stable"
same "a version deeper inside mos" '{"mos":{"frontend":{"version":"0.1.350","channel":"beta"},"version":"0.6.4","channel":"stable"}}' "0.6.4-stable"
same "channel before version" '{"mos":{"channel":"stable","version":"0.6.4"}}' "0.6.4-stable"
same "flat layout with a nested version elsewhere" '{"kernel":{"version":"6.12.1"},"version":"0.6.4","channel":"stable"}' "0.6.4-stable"
same "mos is not an object: the flat layout counts" '{"mos":"yes","version":"0.6.4","channel":"stable"}' "0.6.4-stable"
same "an empty mos object hides the flat layout" '{"mos":{},"version":"0.6.4","channel":"stable"}' ""
same "version already ends in the channel" '{"mos":{"version":"0.7.0-alpha","channel":"alpha.4"}}' "0.7.0-alpha"
same "numbers, true and null elsewhere" '{"mos":{"version":"0.6.4","channel":"stable","n":12,"ok":true,"none":null},"count":3}' "0.6.4-stable"
same "braces, colons and commas inside a text value" '{"note":"a {version}, [b]: c","mos":{"version":"0.6.4","channel":"stable"}}' "0.6.4-stable"
same "tabs and line ends" "$(printf '{\r\n\t"mos": {\r\n\t\t"version": "0.6.4",\r\n\t\t"channel": "stable"\r\n\t}\r\n}')" "0.6.4-stable"
same "an empty file" '' ""
same "a list at the top" '[{"version":"0.6.4"}]' ""

echo "== refused without jq"
# jq may answer these; the reader does not guess.
refused "the version given twice" '{"mos":{"version":"0.6.3","version":"0.6.4","channel":"stable"}}'
refused "the channel given twice" '{"mos":{"version":"0.6.4","channel":"stable","channel":"beta"}}'
refused "the flat version given twice" '{"version":"0.6.3","channel":"stable","version":"0.6.4"}'
refused "mos as a list" '{"mos":["x"],"version":"0.6.4","channel":"stable"}'
refused "two mos objects" '{"mos":{"version":"0.6.3"},"mos":{"version":"0.6.4"}}'
refused "a backslash anywhere" '{"mos":{"version":"0.6.4","channel":"stable","note":"a\"b"}}'
refused "the version as a number" '{"mos":{"version":6,"channel":"stable"}}'
refused "the version as an object" '{"mos":{"version":{"version":"0.6.4"},"channel":"stable"}}'
refused "the channel as a list" '{"mos":{"version":"0.6.4","channel":["stable"]}}'
refused "an unfinished file" '{"mos":{"version":"0.6.4","channel":"stable"}'
refused "an unfinished text" '{"mos":{"version":"0.6.4'
refused "one closing brace too many" '{"mos":{"version":"0.6.4"}}}'
refused "words that are not JSON" 'version: "0.6.4"'
{
  printf '{"mos":{"version":"0.6.4","channel":"stable"},"pad":"'
  head -c 17000 /dev/zero | tr '\0' 'x'
  printf '"}\n'
} >"$RELEASE"
if got=$(version_with "$NOJQ") && [ -n "$got" ]; then fail "a file over 16 KiB: got '$got'"; else pass "a file over 16 KiB"; fi

echo "== the start-up check uses the same reader"
printf '%s\n' '{"base":[{"version":"0.6.3","channel":"stable"}],"mos":{"version":"9.9.9","channel":"stable"}}' >"$RELEASE"
if env -i PATH="$NOJQ" NODECONTROL_MOS_RELEASE="$RELEASE" "$BASH_BIN" --norc --noprofile -c '. "$1"; nodecontrol_check_mos' _ "$FUNCS" 2>/dev/null; then
  fail "an unsupported MOS passed because another part of the file names a supported version"
else
  pass "a supported version elsewhere in the file does not pass the check"
fi

if [ "$FAILED" = 0 ]; then echo "all checks passed"; else echo "FAILED"; fi
exit "$FAILED"
