# MOS NodeControl

MOS NodeControl is a community MOS plugin for managing independent MOS servers on one LAN. Each node has a WebUI dashboard, a local agent and its own persistent identity. The Proxmox hosts running MOS guests require no integration.

**0.0.2 is a private rough-test build for MOS 0.6.3-stable on amd64.** It includes paired-node inventory, LXC, Docker and Compose lifecycle actions, task history, offline moves, maintenance mode and sequential evacuation. Live MOS acceptance, Hub installation and the public release are pending.

Start with the [VM installation instructions](docs/INSTALL.md), [pairing and discovery](docs/USAGE.md) and [workload migration guide](docs/ROUGH-TEST.md).

## Operating scope

Pair each participating node with its peers. An administrator explicitly unlocks discovery and then write access locally. Managed migrations require a profile on each participating node. The source stops before transferring a zstd archive over pinned mutual TLS. The destination starts after accepting a durable grant. Retained source files support inspection and recovery.

Supported moves cover privileged directory-backed LXC on ext4 and self-contained MOS Compose stacks with mapped persistent storage. VM migration, live migration and automatic failover are outside this version.

## Building from source

Needs Git, make, Go 1.24 or newer, Node.js 20.19 or newer with npm, `dpkg-deb` and shellcheck.

```bash
make test           # unit tests, shell tests, shellcheck, metadata and hygiene checks
make package        # builds dist/mos-nodecontrol_<version>_amd64.deb and the other release files
make test-package   # checks what package produced
```

`make package` writes:

| File | What it is |
|---|---|
| `dist/mos-nodecontrol_<X.Y.Z>_amd64.deb` | The package MOS installs: the agent, the command the page runs, and the built page. |
| `dist/mos-nodecontrol_<X.Y.Z>_amd64.deb.md5` | Its checksum, which MOS verifies. |
| `dist/mos-nodecontrol-<X.Y.Z>-release.tar.gz` | The same files laid out the way MOS keeps an installed plugin, for inspection and side-loading. |
| `dist/SHA256SUMS` | Checksums of the three files above. |

For `arm64`, run `make build ARCH=arm64` (cross-compile check; the 0.0.1 release is amd64 only).

## Repository layout

```text
agent/        Go module: the node agent, the status command, internal packages
page/         the MOS plugin page (Vue)
functions     plugin hooks (bash), read by MOS from the repository root
settings.json default plugin settings (non-secret only)
packaging/    .deb build
hub/          template for a separate MOS Hub repository
docs/         design, platform notes, testing, open loops
tests/        shell tests
```

Start with [`docs/README.md`](docs/README.md). Agents and contributors: read [`AGENTS.md`](AGENTS.md) first.

## Licence

[MIT](LICENSE), Copyright (c) 2026 StarlightDaemon. No code from MOS's own repositories is included; see [`DECISIONS.md`](DECISIONS.md) D-002.
