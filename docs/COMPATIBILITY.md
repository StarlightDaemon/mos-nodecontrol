# Compatibility

| Configuration | Local evidence | MOS acceptance |
|---|---|---|
| MOS 0.6.3-stable, amd64, sysvinit | Hook fixtures, Go tests and package inspection for foundation | Earlier beta builds installed from the Hub and installer, rebooted and updated. Current-version acceptance remains open. |
| MOS 0.6.4-stable, amd64, sysvinit | Accepted by every version check since 0.9.14; release-file parsing tested with the 0.6.4 field layout. Public MOS sources show no change to the plugin installer, hooks or release-file parsing between 0.6.3 and 0.6.4 (`docs/mos-platform-notes.md`) | Tested through 0.9.27, including updates, pairing, reboots, remote actions, moves and recovery. See [release checklist](ROADMAP.md) for gaps. |
| MOS 0.6.3-stable, arm64 | Foundation binaries cross-compiled in scaffold record | Runtime untested |
| Other or unreadable MOS release | Foundation hooks check version before startup | New migrations must remain disabled until separately validated |
| Privileged directory-backed LXC on ext4, single LAN | Target for offline migration | Moves, data checks and refusal on the former owner observed. Independent network identity and MOS backup restoration still need verification. |
| Native LXC pool separate from plugin storage | Signed move and return in simulated hosts, local runtime recovery test | Requires a writable mounted ext4 pool with a verifiable filesystem UUID. Test bind mounts, pool changes, interrupted recovery and return on MOS. No relocation of existing profiles. |
| Single veth with differently named Linux bridges | Local signed move and return with simulated hosts and native helpers | Both ends must support labels. Check physical switching, application traffic, interrupted activation and return on MOS. Bonds, per-port VLAN filtering, multiple uplinks and macvlan translation are excluded. |
| Docker Compose, named volumes, explicitly mapped binds | Target for offline project migration | Both data types survived round trips and recovery after a port conflict. Native and MOS starts on the former owner failed as expected. Application consistency still needs independent checks. |
| Stopped directory-backed LXC | Ordered transfer, interrupted installation, preserved stop and return with simulated runtimes | Requires updated source and destination. Check native state, reboot and a separate Start on MOS. |
| Standalone Docker | Inventory and exclusion from evacuation | No standalone migration acceptance. |
| Virtual machines | Evacuation reports exclusions when libvirt is available | Both offline and live transfer remain unqualified. |
| Destination host changes | Normal transfers cannot create pools or change host network settings | Separate administrator-approved preparation remains unqualified. |

**LXC containers a move refuses.** Many containers made in MOS are not supported, and the move check refuses them before anything changes: unprivileged containers (MOS writes `lxc.idmap` for them), containers with bind mounts (`lxc.mount.entry` or `lxc.mount.fstab`), device rules, a second network interface, an include other than `common.conf`, and containers whose backing storage is not a plain folder (`dir`; btrfs-backed containers are not converted). The custom icon and the place in MOS's container order do not move; the destination shows the default icon and lists the container last.

A migration eligibility decision must record MOS and agent versions at both ends, protocol version, workload kind, architecture, required CPU features, storage and network mapping. Unknown capability results block new migrations. Existing fences must continue through an upgrade, even when new operations are suspended. Revalidate L20–L26 and L30 after changes to MOS boot, LXC discovery or plugin removal. Runtime support requires a dated evidence entry in TESTING.md.

The 0.0.2 rough-test package contains both native adapters. Runtime prerequisites include Python 3.9 or later and the system nobody account for archive import, GNU tar with ACL/xattr support, zstd, findmnt, Linux renameat2 and the relevant LXC or Docker Compose commands. Compose requires config JSON output and up --wait support. The agent and CLI remain static Go executables. The full build uses a root-run agent and helper. Validate the actual guest binaries, filesystems and MOS routes during rough testing. Since 0.9.8 the plugin asks MOS to install `zstd` and `acl` itself through its root `packages` list (installed with the plugin and again at every boot), because MOS 0.6.3-stable ships without them.

**Python 3** (`/usr/bin/python3`) runs the three move helpers. MOS does not list it among its own packages; in MOS 0.6.4 it comes with Debian's `yq`, which MOS does list (mos-rootfs `chroot-script.sh` L22 to L27). The plugin checks for it: the install and boot hooks warn when it is missing, the agent reports it as a warning in its health report, and adopting, preparing and moving workloads are refused with a message that names it. Everything else (the page, pairing, start checks) works without it. It is not added to the `packages` list, which would make the plugin download it at every boot on a MOS that dropped it (a decision for the maintainer, D-080).

**Compose stack names** must be lower case (`a` to `z`, digits, `-`, `_`) to be moved. MOS runs Compose in `compose_<stack>` without naming the project, so Compose names it after the folder in lower case; MOS accepts capitals in stack names. A stack named `MyApp` would be one project to MOS and another to the plugin, so it is refused, and so is a top-level `name:` in its `compose.yaml`. The top level of `compose.yaml` must also be plain keys at the start of a line, with LF or CRLF line ends: a `{…}` or JSON top level, an indented top level, or `?` keys, tags, anchors, merge keys or quoted keys at the top level are refused.

**Compose image pulls.** An automatic move accepts an omitted pull policy or `pull_policy: never`. An explicit `never` stays in that service's definition on the destination and on return. Other explicit policies block the move. Both servers must already have the image identified by its digest. MOS project creation and image updates are independent operations. Check their network requirements separately.

## Adding a MOS version

The plugin starts only on the MOS versions it names (D-003). When MOS publishes a new version, a plugin release has to add it. The list is one line, in the file `SUPPORTED_MOS` at the repository root, for example `0.6.3-stable 0.6.4-stable`.

1. **Look before you add.** Compare the new MOS version with the last supported one in the places the plugin depends on: the plugin installer and hooks, the release file `/etc/mos-release.json`, the plugin query route, the Docker, LXC and Compose routes the agent calls, and the boot script. Write what you found in `docs/mos-platform-notes.md`. Adding a version says "this was checked", so do not add one unseen.
2. **Change the one line.** Add the version to `SUPPORTED_MOS` as `<version>-<channel>`, separated from the others by a space. Remove a version the same way.
3. **Run `make supported-mos`.** It rewrites the version lines in the four files that each need their own copy: `functions` (the hooks), `agent/internal/mos/mos.go` (the agent), `tools/preflight.sh` (the diagnostic tool) and `packaging/windows/install.sh.in` (the side-load installer).
4. **Run `make test`.** `make check-mos` is part of it and fails when one of the four differs from the line. Some tests name the supported versions on purpose (`agent/internal/mos/mos_test.go`, `tests/installer_test.py`, `tests/functions_test.sh`): they will fail and show you each expectation to extend. That is intended; a version is not added by accident.
5. **Update the table at the top of this file** and the `CHANGELOG.md`, and release. Servers get the new version with the plugin update; a server that was already updated to the new MOS starts the agent again after it.

What this does not do: it does not let the agent start on a MOS version that is not in the list, and nothing fetches the list from anywhere. A server updated to a newer MOS before the plugin supports it shows the message described in [TROUBLESHOOTING.md](TROUBLESHOOTING.md) and keeps its identity and pairings.

## Graphical candidate

The Windows kit uses Windows OpenSSH Client with a root login on the guest. Normal plugin operation uses an authenticated HTTPS MOS browser session. The 0.9.4 runtime on MOS and the Windows installer require operator acceptance. The WebUI accepts the current interactive administrator JWT. A real role-change and expiration check are part of the guest tests. NodeControl 0.0.2 observations established successful local LXC and Docker discovery on MOS 0.6.3-stable. For the exact migration profile supported by graphical preparation, see OPERATOR.md.

Retained-data removal requires Linux openat2 with mount-crossing restrictions. A failed cleanup remains eligible for a retry. Source size estimation uses GNU du.
