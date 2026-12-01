# Changelog

Versions are plain `X.Y.Z`. Nothing has been released yet.

## 0.9.0 (private candidate for v1 acceptance)

- Cluster resource tree with node hostnames, workload selection and a downloadable cluster report.
- First-install storage selection before generating a node identity. A separate public location record preserves the selected state path across uninstall and reinstall. Missing or changed recorded identities block startup.
- Graphical LXC preparation with optional destination rename. Graphical MOS Compose preparation validates a portable project, pins images, maps data, stages a gated destination and verifies the protected source.
- Evacuation preview, additional destination preparation, reconciliation of interrupted moves, and bilateral disconnection when the peer is reachable.

## 0.1.0 (private integration build)

- Connect an existing interactive MOS administrator login from the plugin. Select a mounted task pool and a local cluster address in the page.
- Add a node by its HTTPS address and approve in the other MOS window. The dashboards exchange signed invitations. Remove a local trust entry from its peer row.
- Enable and lock workload controls in the page. Filter inventory and prepare eligible LXC containers for offline migration.
- A Windows private installer verifies and stages the package, starts it immediately and checks the running version and identity.

## 0.0.2 (private rough-test build)

- Node resource observations, pinned mutual TLS discovery, reciprocal enrollment, local revocation and a peer dashboard. Acceptance on MOS is pending.
- Local MOS inventory and typed start, stop and restart for LXC, Docker and Compose, with signed dashboard commands and pool-backed task histories.
- Offline LXC and Compose migration, range-resumable transfer, source quarantine, owner epochs, preflight, maintenance and evacuation. The console registers local profiles and adopts source workloads.
- Optional terminal task notifications through the MOS notification socket.

## 0.0.1 (unreleased)

The "foundation" slice: prove that the scaffold produces a package MOS can install, start, keep alive across reboots and uninstall without losing the node's identity.

### Changed (before release)

- The plugin id is `nodecontrol`, not `mos-nodecontrol`, so MOS's two derived plugin names agree (DECISIONS D-001). The Debian package, file names, repository and module keep `mos-nodecontrol`.

### Added

- Repository scaffold: layout, conventions, `Makefile`, CI and release workflows, documentation.
- `nodecontrold`, a static Go agent: single-instance lock, size-capped log file (a mounted pool when configured, otherwise `/var/log`), persistent node identity (UUID plus ed25519 key, private key mode 0600), and `GET /health` on a Unix socket.
- `nodecontrol-ctl status`, the command the page runs through MOS's plugin query API.
- `functions` with the `pre_install`, `install`, `mos_start`, `plugin_update`, `mos_osupdate` and `uninstall` hooks. The agent starts fully detached and `mos_start` returns at once. A MOS 0.6.3-stable version gate sits in every hook.
- A one-page Vue status view.
- `.deb` packaging with `dpkg-deb`, an `.md5` checksum, and a side-loadable copy of the plugin folder.
- Hub repository template.
- Tests: Go unit tests for identity, health, config, logging, the MOS release reader and the run loop; shell tests that run the real agent through a harness imitating MOS's boot script; package, metadata and hygiene checks.

### Unreleased development verification tools

Read-only placement and evacuation previews, archive length and SHA-256 verification, a rootless filesystem metadata fixture and a model of the single-owner protocol are available for evaluation. The development dashboard has a mounted Vue test with a mock MOS host.
