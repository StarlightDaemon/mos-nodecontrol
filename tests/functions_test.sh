#!/bin/bash
# shellcheck disable=SC2016,SC2012  # single-quoted bash -c bodies and ls on known directories are intentional here
# Tests for the plugin's `functions` file, using the real agent binary and a
# harness that imitates how MOS runs the hooks. No live MOS is involved.
#
# Needs: `make build-agent` (the Makefile target test-shell does that).
set -uo pipefail
# shellcheck source=tests/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

FUNCS=$ROOT/functions
BIN=$ROOT/agent/bin/$ARCH/nodecontrold
CTL=$ROOT/agent/bin/$ARCH/nodecontrol-ctl
if [ ! -x "$BIN" ] || [ ! -x "$CTL" ]; then
  echo "build the agent first: make build-agent" >&2
  exit 2
fi

T=$(new_tmp)
cleanup() {
  if [ -f "$T/r/nodecontrold.pid" ]; then
    kill -KILL "$(cat "$T/r/nodecontrold.pid")" 2>/dev/null || true
  fi
  rm -rf "$T"
}
trap cleanup EXIT

# Everything the hooks and the agent consult lives in the temp dir.
export NODECONTROL_BIN=$BIN
export NODECONTROL_RUN_DIR=$T/r
export NODECONTROL_STATE_DIR=$T/state
export NODECONTROL_LOG_DIR=$T/log
export NODECONTROL_SETTINGS=$T/none.json
export NODECONTROL_MOS_RELEASE=$T/release.json
# The real agent runs here: keep it off the network (no listener, no discovery).
export NODECONTROL_LAN=off
PIDFILE=$T/r/nodecontrold.pid

write_release() { printf '%s\n' "$1" >"$NODECONTROL_MOS_RELEASE"; }
SUPPORTED='{"mos":{"version":"0.6.3","channel":"stable"}}'

# Runs one function from `functions` in a fresh shell, like MOS's bash -c.
hook() { bash --norc --noprofile -c '. "$1"; shift; "$@"' _ "$FUNCS" "$@"; }

echo "== sourcing has no side effects"
mkdir -p "$T/src"
out=$(cd "$T/src" && env -i PATH="$PATH" bash --norc --noprofile -c \
  'compgen -v | sort >"$2"; . "$1" || exit 99; compgen -v | sort >"$3"' _ "$FUNCS" "$T/src/before" "$T/src/after" 2>&1)
rc=$?
check "sourcing exits 0" test "$rc" -eq 0
check "sourcing prints nothing" test -z "$out"
check "sourcing defines no variables" cmp -s <(grep -vx PIPESTATUS "$T/src/before") <(grep -vx PIPESTATUS "$T/src/after")
check "sourcing creates no files" test "$(ls "$T/src" | tr '\n' ' ')" = "after before "

defined=$(env -i PATH="$PATH" bash --norc --noprofile -c '. "$1"; declare -F | sed "s/^declare -f //"' _ "$FUNCS" | sort)
for h in pre_install install mos_start plugin_update mos_osupdate uninstall; do
  check "hook $h is defined" grep -qx "$h" <<<"$defined"
done
stray=$(grep -vxE 'pre_install|install|mos_start|plugin_update|mos_osupdate|uninstall|nodecontrol_[a-z_]+' <<<"$defined" || true)
check "every other function is prefixed nodecontrol_" test -z "$stray"

echo "== MOS version detection"
mos_version() { # <PATH> -> prints the version or nothing; exit status is the function's
  env -i PATH="$1" NODECONTROL_MOS_RELEASE="$NODECONTROL_MOS_RELEASE" \
    "$BASH_BIN" --norc --noprofile -c '. "$1"; nodecontrol_mos_version' _ "$FUNCS" 2>/dev/null
}
BASH_BIN=$(command -v bash) # absolute: env -i PATH=... would not find it otherwise
NOJQ=$T/nojq
mkdir -p "$NOJQ"
for tool in sed head; do ln -s "$(command -v "$tool")" "$NOJQ/$tool"; done
if env -i PATH="$NOJQ" "$BASH_BIN" --norc --noprofile -c 'command -v jq' >/dev/null 2>&1; then
  fail "the no-jq PATH still finds jq"
fi

expect_version() { # <description> <json> <expected>
  local desc=$1 json=$2 want=$3 got p
  write_release "$json"
  for p in "$PATH" "$NOJQ"; do
    got=$(mos_version "$p") || got=""
    if [ "$got" = "$want" ]; then
      pass "$desc ($([ "$p" = "$NOJQ" ] && echo sed || echo jq))"
    else
      fail "$desc ($([ "$p" = "$NOJQ" ] && echo sed || echo jq)): got '$got', want '$want'"
    fi
  done
}
expect_version "nested layout" "$SUPPORTED" "0.6.3-stable"
expect_version "flat layout" '{"version":"0.6.3","channel":"stable"}' "0.6.3-stable"
expect_version "channel suffix dropped" '{"mos":{"version":"0.7.0","channel":"alpha.4"}}' "0.7.0-alpha"
expect_version "no channel" '{"mos":{"version":"0.6.3"}}' "0.6.3"
expect_version "pretty-printed" '{
  "mos": {
    "version": "0.6.3",
    "channel": "stable"
  }
}' "0.6.3-stable"
expect_version "no version" '{"mos":{"channel":"stable"}}' ""
expect_version "not JSON" 'this is not json' ""
rm -f "$NODECONTROL_MOS_RELEASE"
if mos_version "$PATH" >/dev/null; then fail "missing release file accepted"; else pass "missing release file is an error"; fi

echo "== compatibility check"
write_release "$SUPPORTED"
check "supported MOS passes" hook nodecontrol_check_mos
write_release '{"mos":{"version":"0.6.4","build":"20261205-0830","channel":"stable","frontend":"0.1.350"},"base":[]}'
check "MOS 0.6.4-stable passes" hook nodecontrol_check_mos
write_release '{"version":"0.6.4","channel":"stable"}'
check "MOS 0.6.4-stable flat layout passes" hook nodecontrol_check_mos
write_release '{"mos":{"version":"0.6.4","channel":"beta"}}'
if hook nodecontrol_check_mos >/dev/null 2>&1; then fail "0.6.4-beta accepted"; else pass "0.6.4-beta refused"; fi
write_release '{"mos":{"version":"0.6.5","channel":"stable"}}'
if msg=$(hook nodecontrol_check_mos 2>&1 >/dev/null); then fail "unsupported MOS accepted"; else pass "unsupported MOS returns non-zero"; fi
check "the message says why" grep -q 'not supported' <<<"$msg"
check "the message lists both versions" grep -q 'supported: 0.6.3-stable 0.6.4-stable' <<<"$msg"
if NODECONTROL_SUPPORTED_MOS="0.6.3-stable 0.6.5-stable" hook nodecontrol_check_mos >/dev/null 2>&1; then
  pass "supported list can be overridden"
else
  fail "supported list override ignored"
fi
rm -f "$NODECONTROL_MOS_RELEASE"
if msg=$(hook nodecontrol_check_mos 2>&1 >/dev/null); then fail "unknown MOS accepted"; else pass "unknown MOS returns non-zero"; fi
check "unknown MOS message" grep -q 'cannot determine' <<<"$msg"

echo "== a missing Python 3 is named, and only warned about"
if msg=$(NODECONTROL_PYTHON=$T/no-python3 hook nodecontrol_check_python 2>&1); then pass "missing Python 3 does not fail the hook"; else fail "missing Python 3 failed the hook"; fi
check "the warning names Python 3 and what is refused" grep -q "Python 3 is missing at $T/no-python3: adopting, preparing and moving workloads will be refused" <<<"$msg"
check "present Python 3 is silent" test -z "$(NODECONTROL_PYTHON=/bin/sh hook nodecontrol_check_python 2>&1)"

echo "== hooks refuse on an unsupported MOS and start nothing"
write_release '{"mos":{"version":"0.9.0","channel":"stable"}}'
for h in pre_install install mos_start plugin_update; do
  if hook "$h" >/dev/null 2>&1; then fail "$h succeeded on unsupported MOS"; else pass "$h refuses on unsupported MOS"; fi
done
check "no agent was started" test ! -e "$PIDFILE"
check "mos_osupdate only reports" hook mos_osupdate
printf '#!/bin/sh\nprintf "%%s|" "$@" >"%s"\n' "$T/notified" >"$T/fake-notify"
chmod 0755 "$T/fake-notify"
check "mos_osupdate reports even with a failing notifier" env NODECONTROL_NOTIFY=/bin/false bash --norc --noprofile -c '. "$1"; mos_osupdate' _ "$FUNCS"
NODECONTROL_NOTIFY=$T/fake-notify hook mos_osupdate >/dev/null 2>&1
check "mos_osupdate outside an updater names MOS or its kernel" grep -q '^-t|MOS NodeControl|-m|MOS or its kernel is being updated. MOS NodeControl supports MOS 0.6.3-stable 0.6.4-stable. .*stay stopped after the restart.*|-p|warning|$' "$T/notified"
# MOS sources the file in a subshell of its updater, so $0 names the updater.
NODECONTROL_NOTIFY=$T/fake-notify bash --norc --noprofile -c '. "$1"; mos_osupdate 6.12.40-mos' /usr/local/bin/mos-os_update "$FUNCS" >/dev/null 2>&1
check "a MOS update names the supported versions" grep -q '^-t|MOS NodeControl|-m|MOS is being updated (with kernel 6.12.40-mos). MOS NodeControl supports MOS 0.6.3-stable 0.6.4-stable. .*stay stopped after the restart.*|-p|warning|$' "$T/notified"
NODECONTROL_NOTIFY=$T/fake-notify bash --norc --noprofile -c '. "$1"; mos_osupdate 6.12.40-mos' /usr/local/bin/mos-kernel_update "$FUNCS" >/dev/null 2>&1
check "a kernel-only update says the MOS version stays" grep -q '^-t|MOS NodeControl|-m|The MOS kernel is being updated to 6.12.40-mos. The MOS version stays the same, so MOS NodeControl is not affected.|-p|warning|$' "$T/notified"

echo "== runtime ownership checks"
write_release "$SUPPORTED"
mkdir -m 0755 "$T/link-target"
ln -s "$T/link-target" "$T/unsafe-run"
for h in install plugin_update uninstall; do
  if NODECONTROL_RUN_DIR=$T/unsafe-run hook "$h" >/dev/null 2>&1; then
    fail "$h accepted a linked runtime directory"
  else
    pass "$h refused a linked runtime directory"
  fi
done
check "hooks preserve linked directory mode" test "$(stat -c %a "$T/link-target")" = 755
mkdir -m 0700 "$T/unsafe-pid"
touch "$T/pid-target"
ln -s "$T/pid-target" "$T/unsafe-pid/nodecontrold.pid"
for h in install plugin_update uninstall; do
  if NODECONTROL_RUN_DIR=$T/unsafe-pid hook "$h" >/dev/null 2>&1; then
    fail "$h accepted a linked PID file"
  else
    pass "$h refused a linked PID file"
  fi
done
check "hooks preserve the rejected PID link" test -L "$T/unsafe-pid/nodecontrold.pid"

echo "== mos_start the way the boot script runs it"
write_release "$SUPPORTED"

# Imitates /etc/init.d/installplugins-mos: the hook runs under `timeout -s KILL`
# with stdout and stderr piped to a reader that only finishes when EVERY holder
# of the pipe has closed it. An agent that kept the pipe would hang this.
boot_hook() {
  local t0 t1
  t0=$(date +%s%N)
  timeout -s KILL 60 bash -c '
    unset -f mos_start
    . "$1"
    declare -F mos_start >/dev/null 2>&1 || exit 100
    readlink /proc/$$/fd/1 >"$2"
    echo "Executing start script"
    mos_start
  ' bash "$FUNCS" "$T/hook.pipe" 2>&1 | cat >"$T/hook.out"
  HOOK_RC=${PIPESTATUS[0]}
  t1=$(date +%s%N)
  HOOK_MS=$(((t1 - t0) / 1000000))
}

wait_status() { # <wanted status>: polls the agent through nodecontrol-ctl
  for _ in $(seq 1 100); do
    if "$CTL" status --strict 2>/dev/null | grep -q "\"status\":\"$1\""; then return 0; fi
    sleep 0.1
  done
  return 1
}
node_id() { "$CTL" status 2>/dev/null | sed -n 's/.*"node_id":"\([^"]*\)".*/\1/p'; }

boot_hook
check "mos_start exits 0" test "$HOOK_RC" -eq 0
check "mos_start returned quickly (${HOOK_MS} ms)" test "$HOOK_MS" -lt 3000
check "the hook's own output reached the pipe" grep -q 'Executing start script' "$T/hook.out"
check "a pidfile exists" test -s "$PIDFILE"
PID=$(cat "$PIDFILE")
check "the agent is running" kill -0 "$PID"
check "the pid is the agent binary" test "$(readlink "/proc/$PID/exe")" = "$BIN"
check "the test agent was told to stay off the network" grep -qz 'NODECONTROL_LAN=off' "/proc/$PID/environ"
for fd in 0 1 2; do
  check "agent fd $fd points at /dev/null" test "$(readlink "/proc/$PID/fd/$fd")" = /dev/null
done
PIPE=$(cat "$T/hook.pipe")
holds_pipe=no
for l in /proc/"$PID"/fd/*; do
  [ "$(readlink "$l")" = "$PIPE" ] && holds_pipe=yes
done
check "the agent holds no end of the hook's pipe ($PIPE)" test "$holds_pipe" = no
check "the agent keeps running after the hook returned" kill -0 "$PID"
check "the agent reports healthy through nodecontrol-ctl" wait_status ok
ID1=$(node_id)
check "a node id was assigned" test -n "$ID1"

boot_hook
check "a second mos_start exits 0" test "$HOOK_RC" -eq 0
check "a second mos_start is quick" test "$HOOK_MS" -lt 3000
check "a second mos_start leaves the same process" test "$(cat "$PIDFILE")" = "$PID"

echo "== plugin_update restarts the agent and keeps the identity"
if msg=$(NODECONTROL_PYTHON=$T/no-python3 hook plugin_update 2>&1); then pass "plugin_update exits 0"; else fail "plugin_update exits 0"; fi
check "plugin_update warns when Python 3 is missing" grep -q "Python 3 is missing at $T/no-python3" <<<"$msg"
check "the old process is gone" bash -c "! kill -0 $PID 2>/dev/null"
check "a new process is running" bash -c "[ -s '$PIDFILE' ] && [ \"\$(cat '$PIDFILE')\" != '$PID' ] && kill -0 \"\$(cat '$PIDFILE')\""
check "the agent is healthy again" wait_status ok
check "the node id is unchanged" test "$(node_id)" = "$ID1"

echo "== uninstall stops the agent and keeps the state"
NEWPID=$(cat "$PIDFILE")
if hook uninstall >/dev/null 2>&1; then pass "uninstall exits 0"; else fail "uninstall exits 0"; fi
check "the agent is stopped" bash -c "! kill -0 $NEWPID 2>/dev/null"
check "the socket is gone" test ! -e "$T/r/agent.sock"
check "the identity record is kept" test -s "$T/state/identity.json"
check "the private key is kept (mode 600)" test "$(stat -c %a "$T/state/node.key")" = 600
if out=$("$CTL" status); then pass "status with no agent exits 0 (the MOS query API discards output otherwise)"; else fail "status with no agent exits 0"; fi
check "status with no agent says stopped" grep -q '"status":"stopped"' <<<"$out"
if "$CTL" status --strict >/dev/null 2>&1; then fail "--strict should fail with no agent"; else pass "status --strict exits non-zero with no agent"; fi

echo "== after a 'reboot' the same identity comes back"
boot_hook
check "mos_start after uninstall exits 0" test "$HOOK_RC" -eq 0
check "the agent is healthy again" wait_status ok
check "the node id is the original one" test "$(node_id)" = "$ID1"
hook uninstall >/dev/null 2>&1

finish
