# MOS NodeControl

An unofficial, open-source community plugin for [MOS](https://docs.mos-official.net/), a Devuan-based NAS operating system. NodeControl turns independent MOS servers into **nodes under one control**: one dashboard for every node, in the style of Proxmox, and later the ability to stop a workload (an LXC container first, then Docker, then VMs) on one node and start it on another.

It is a federation of independent nodes, **not** a high-availability cluster. Every node stays a normal, separately administered MOS server. There is no automatic failover and no consensus in the early versions.

> **Development status.** The frozen 0.0.1 foundation package is awaiting MOS installation and reboot evidence. This checkout also contains work toward read-only discovery and durable tasks. The package version will advance after milestone acceptance.

This project is not affiliated with or endorsed by the MOS developers.

Development work toward federation is on the local development branch. See the [usage guide](docs/USAGE.md) for read-only discovery, workload inventory and durable inventory tasks. For milestone evidence and remaining gates, see the [development record](docs/DEVELOPMENT.md).

## What 0.0.1 does

- Installs as a MOS plugin and shows a status page: node ID, plugin version, agent uptime, MOS version and log-pool state.
- Runs `nodecontrold`, a static Go agent started from the plugin's `mos_start` hook. It detaches fully, never needs the network to start, and waits for storage that is not mounted yet.
- Creates a persistent node identity on first run (a random UUID and an ed25519 keypair) and keeps it across reboots, updates and uninstalls.
- Answers `GET /health` on a Unix socket only. There is no network listener.
- Refuses to start on any MOS version other than 0.6.3-stable.

## Installing

Not released yet. When it is, releases will be published as GitHub releases with plain `X.Y.Z` tags, and a listing for a MOS Hub repository is planned (`hub/` holds a template). Until then, build from source.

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
