# MOS NodeControl

MOS NodeControl is a community MOS plugin for managing independent MOS servers on one LAN. Each node has a WebUI dashboard, a local agent and its own persistent identity. The Proxmox hosts running MOS guests require no integration.

> **Test build.** Not yet accepted on real MOS servers. Use it only on disposable test machines.

Targets MOS 0.6.3-stable on amd64. It includes paired-node inventory, LXC, Docker and Compose lifecycle actions, task history, offline moves, maintenance mode and sequential evacuation.

## Install

In the MOS WebUI, on each server:

1. **Settings → System Configuration → MOS Hub Settings:** turn on the MOS Hub, add `https://github.com/StarlightDaemon/mos-nodecontrol` as a repository, save, then **Refresh**.
2. **MOS Hub → Plugins → MOS NodeControl → Install.**
3. **Plugins → MOS NodeControl → Open → Choose storage** (an ext4 pool) **→ Use pool**, then **Connect MOS session**.

Or paste one command into the MOS terminal (runs as root):

```bash
curl -fsSL https://github.com/StarlightDaemon/mos-nodecontrol/releases/latest/download/install.sh -o /tmp/nc-install.sh && bash /tmp/nc-install.sh
```

Then do step 3. Details and checks: [docs/INSTALL.md](docs/INSTALL.md). Pairing and moving workloads: [operator guide](docs/OPERATOR.md).

## Operating scope

Pair each participating node with its peers. An administrator explicitly unlocks discovery and then write access locally. Managed migrations require a profile on each participating node. The source stops before transferring a zstd archive over pinned mutual TLS. The destination starts after accepting a durable grant. Retained source files support inspection and recovery.

Supported moves cover privileged directory-backed LXC on ext4 and self-contained MOS Compose stacks with mapped persistent storage. VM migration, live migration and automatic failover are outside this version.

## Building from source

Needs Git, make, Go 1.24 or newer, Node.js 20.19 or newer with npm, `dpkg-deb` and shellcheck.

```bash
make test           # unit tests, shell tests, shellcheck, metadata and hygiene checks
make package        # builds dist/mos-nodecontrol_<version>_amd64.deb and the other release files
make installer      # writes dist/install.sh (the one-command installer)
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
maintainer.json, plugins/   this repository's own MOS Hub listing
docs/         design, platform notes, testing, open loops
tests/        shell tests
```

Start with [`docs/README.md`](docs/README.md). Agents and contributors: read [`AGENTS.md`](AGENTS.md) first.

## Licence

[MIT](LICENSE), Copyright (c) 2026 StarlightDaemon. No code from MOS's own repositories is included; see [`DECISIONS.md`](DECISIONS.md) D-002.
