# Compatibility

| Configuration | Local evidence | MOS acceptance |
|---|---|---|
| MOS 0.6.3-stable, amd64, sysvinit | Hook fixtures, Go tests and package inspection for foundation | Installation, WebUI role checks, reboot, update and uninstall pending |
| MOS 0.6.4-stable, amd64, sysvinit | Accepted by every version check since 0.9.14; release-file parsing tested with the 0.6.4 field layout. Public MOS sources show no change to the plugin installer, hooks or release-file parsing between 0.6.3 and 0.6.4 (`docs/mos-platform-notes.md`) | Not yet run on MOS 0.6.4 |
| MOS 0.6.3-stable, arm64 | Foundation binaries cross-compiled in scaffold record | Runtime untested |
| Other or unreadable MOS release | Foundation hooks check version before startup | New migrations must remain disabled until separately validated |
| Privileged directory-backed LXC on ext4, single LAN | Target for offline migration | Archive fidelity, start-path fencing, MAC handling and independent network observation pending |
| Docker Compose, named volumes, explicitly mapped binds | Target for offline project migration | Restart policies, application consistency and destination checks pending |

A migration eligibility decision must record MOS and agent versions at both ends, protocol version, workload kind, architecture, required CPU features, storage and network mapping. Unknown capability results block new migrations. Existing fences must continue through an upgrade, even when new operations are suspended. Revalidate L20–L26 and L30 after changes to MOS boot, LXC discovery or plugin removal. Runtime support requires a dated evidence entry in TESTING.md.

The 0.0.2 rough-test package contains both native adapters. Runtime prerequisites include Python 3.9 or later and the system nobody account for archive import, GNU tar with ACL/xattr support, zstd, findmnt, Linux renameat2 and the relevant LXC or Docker Compose commands. Compose requires config JSON output and up --wait support. The agent and CLI remain static Go executables. The full build uses a root-run agent and helper. Validate the actual guest binaries, filesystems and MOS routes during rough testing. Since 0.9.8 the plugin asks MOS to install `zstd` and `acl` itself through its root `packages` list (installed with the plugin and again at every boot), because MOS 0.6.3-stable ships without them.

## Graphical candidate

The Windows kit uses Windows OpenSSH Client with a root login on the guest. Normal plugin operation uses an authenticated HTTPS MOS browser session. The 0.9.4 runtime on MOS and the Windows installer require operator acceptance. The WebUI accepts the current interactive administrator JWT. A real role-change and expiration check are part of the guest tests. NodeControl 0.0.2 observations established successful local LXC and Docker discovery on MOS 0.6.3-stable. For the exact migration profile supported by graphical preparation, see OPERATOR.md.

Retained-data removal requires Linux openat2 with mount-crossing restrictions. A failed cleanup remains eligible for a retry. Source size estimation uses GNU du.
