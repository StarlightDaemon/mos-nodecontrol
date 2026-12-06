#!/bin/bash
# MOS NodeControl pre-install check. Read-only: it changes nothing on the server.
#
# Run in the MOS WebUI terminal (as root):
#   curl -fsSL https://raw.githubusercontent.com/StarlightDaemon/mos-nodecontrol/main/tools/preflight.sh | bash
#
# Prints PASS / WARN / FAIL for each requirement, then writes a detailed report
# to /tmp (RAM on MOS, gone after a reboot). The report stays on this server;
# review it before sharing, because it lists addresses and workload names.
# It never reads keys, tokens, passwords or container environments.
#
# Exit status: 0 when nothing failed, 1 when a requirement failed.

# Everything is inside main(), so bash reads the whole script before running
# any of it (safe when piped from curl).
main() {
  set -u
  local fails=0 warns=0 report
  report=/tmp/nodecontrol-preflight-$(date -u +%Y%m%dT%H%M%SZ).txt

  pass() { printf '  PASS  %s\n' "$*"; }
  warn() { printf '  WARN  %s\n' "$*"; warns=$((warns + 1)); }
  fail() { printf '  FAIL  %s\n' "$*"; fails=$((fails + 1)); }
  info() { printf '  INFO  %s\n' "$*"; }

  echo "MOS NodeControl pre-install check ($(date -u +%Y-%m-%dT%H:%M:%SZ))"
  echo

  # --- Requirements --------------------------------------------------------
  echo 'Requirements'
  if [ "$(id -u)" = 0 ]; then pass 'running as root'; else warn 'not root: some checks may be incomplete (the MOS WebUI terminal runs as root)'; fi

  local mos='unknown'
  if [ -r /etc/mos-release.json ] && command -v jq >/dev/null 2>&1; then
    mos=$(jq -r '(.mos // .) | if .version and .channel then "\(.version)-\(.channel | split(".")[0])" else (.version // "unknown") end' /etc/mos-release.json 2>/dev/null || echo unknown)
  fi
  case "$mos" in
    0.6.3-stable|0.6.4-stable) pass "MOS $mos" ;;
    unknown)      fail 'MOS release not found (/etc/mos-release.json): is this a MOS server?' ;;
    *)            fail "MOS $mos: this version of MOS NodeControl supports 0.6.3-stable and 0.6.4-stable only" ;;
  esac

  local arch
  arch=$(dpkg --print-architecture 2>/dev/null || uname -m)
  if [ "$arch" = amd64 ]; then pass 'architecture amd64'; else fail "architecture $arch: only amd64 packages exist so far"; fi

  local pools
  pools=$(findmnt -rn -t ext4 -o TARGET 2>/dev/null | grep '^/mnt/' || true)
  if [ -n "$pools" ]; then pass "ext4 pool(s) mounted: $(echo "$pools" | tr '\n' ' ')"; else fail 'no ext4 pool mounted under /mnt: the plugin keeps its identity and data on one'; fi

  local missing='' t
  for t in bash jq tar gzip sha256sum md5sum base64 flock dpkg python3 findmnt logger timeout; do
    command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
  done
  if [ -z "$missing" ]; then pass 'tools the plugin and installer need are present'; else fail "missing tools:$missing"; fi

  local auto=''
  for t in zstd getfacl setfacl; do
    command -v "$t" >/dev/null 2>&1 || auto="$auto $t"
  done
  if [ -z "$auto" ]; then pass 'zstd and ACL tools present (used for moves)'; else info "not installed yet:$auto (the plugin installs these itself)"; fi

  local opt=''
  for t in lxc-start lxc-info lxc-ls docker; do
    command -v "$t" >/dev/null 2>&1 || opt="$opt $t"
  done
  if [ -z "$opt" ]; then pass 'LXC and Docker tools present (needed for moves)'; else warn "not found:$opt (needed for moving workloads, not for installing)"; fi

  local bootfs
  bootfs=$(findmnt -rn -o FSTYPE /boot 2>/dev/null || echo unknown)
  case "$bootfs" in
    vfat|fat|msdos|exfat) warn "/boot is $bootfs: file permissions can't be enforced there (the plugin keeps its key on the pool you choose)" ;;
    unknown)              info '/boot is not a separate mount' ;;
    *)                    pass "/boot is $bootfs" ;;
  esac

  if curl -fsSI -m 10 https://github.com >/dev/null 2>&1; then pass 'github.com reachable (needed to install from the MOS Hub)'; else warn 'github.com not reachable: the MOS Hub and the one-command installer need it'; fi

  # --- Current state -------------------------------------------------------
  echo
  echo 'Current state'
  local ctl=/usr/bin/plugins/nodecontrol-ctl
  if [ -x "$ctl" ]; then
    info "MOS NodeControl installed: $("$ctl" version 2>/dev/null || echo 'version unknown')"
    info "agent: $("$ctl" status 2>/dev/null | jq -r '"status \(.status // "unknown"), node \(.node_id // "not created yet")"' 2>/dev/null || echo 'no answer')"
  else
    info 'MOS NodeControl not installed'
  fi
  if [ -L /bin/sh ] || [ -e /bin/sh ]; then info "/bin/sh is $(readlink -f /bin/sh)"; fi

  # --- Detailed report (local file only) -----------------------------------
  {
    sec() { printf '\n===== %s\n' "$*"; }
    run() { printf '$ %s\n' "$*"; timeout 20 "$@" 2>&1 || printf '(exit %s)\n' "$?"; }
    sec 'Release';  run cat /etc/mos-release.json
    sec 'System';   run uname -a; run nproc; run free -m
    sec 'Boot';     run cat /proc/1/comm; run ls -l /bin/sh; run sha256sum /etc/init.d/installplugins-mos
    sec 'Storage';  run findmnt -o TARGET,SOURCE,FSTYPE,OPTIONS /boot; run findmnt -R -o TARGET,SOURCE,FSTYPE /mnt; run df -hT /boot
    sec 'Plugins';  run ls -la /boot/optional/plugins; run ls -la /boot/optional
    sec 'Network';  run ip -br link; run ip -br addr; run ip route show default; run ss -ltn
    sec 'LXC';      run lxc-ls -f
    sec 'Docker';   run docker ps -a --format '{{.Names}}\t{{.Image}}\t{{.Status}}'; run docker compose ls -a
    sec 'Tools';    run tar --version; run zstd --version; run python3 --version; run jq --version
    sec 'Boot log (this boot only; /var/log is in RAM on MOS)'
    grep -h -i -E 'installplugins|nodecontrol|Start script finished|timed out' /var/log/syslog /var/log/messages /var/log/daemon.log /var/log/user.log 2>/dev/null | tail -n 80
  } >"$report" 2>&1

  echo
  if [ "$fails" -eq 0 ]; then
    echo "Result: ready to install ($warns warning(s))."
  else
    echo "Result: $fails requirement(s) failed, $warns warning(s). Fix the FAIL lines before installing."
  fi
  echo "Detailed report: $report (stays on this server; review before sharing)"
  [ "$fails" -eq 0 ]
}

main "$@"
