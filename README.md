# MOS NodeControl

**Manage several MOS servers from one place, and move workloads between them.**

MOS NodeControl is a community plugin for [MOS](https://github.com/mos-nas), the Devuan-based NAS operating system. Install it on each of your MOS servers, pair them, and every server's plugin page shows all of them: their health, their LXC containers, Docker containers and Compose stacks, and a shared task history. From there you can start, stop and restart workloads on any paired server, move an LXC container or a Compose stack from one server to another, and empty a server before maintenance.

Think of it as a Proxmox-style datacenter view for MOS. It links independent servers rather than forming a high-availability cluster: each server keeps working on its own if the others are offline.

> **Early beta (0.9.x).** Every feature below is built and passes automated tests, but none has yet been accepted on real MOS servers. Use it only on test machines whose data you can lose, and keep backups. Real-server testing is under way; see the [release plan](docs/ROADMAP.md).
>
> MOS NodeControl is an independent project. It is not made or endorsed by the MOS developers.

## What it does

| Feature | What you get | Status |
|---|---|---|
| One dashboard | Every paired server's health, CPU, memory, pool space and workloads, with the time of each observation. An offline server shows its last known state. | Beta |
| Pairing | Approve a new server from both MOS pages. Servers then talk over mutual TLS with pinned identities. Removing a server cuts it off. | Beta |
| Remote control | Start, stop and restart LXC, Docker and Compose workloads on any paired server, with a task history recording who did what. Workload controls stay locked until you unlock them on each server. | Beta |
| Move an LXC container | Offline move of a privileged, directory-backed LXC container on ext4 to another server, optionally under a new name. The original is kept, fenced so it can't start, until you remove it. | Beta |
| Move a Compose stack | Offline move of a MOS Compose stack with its named volumes and a dedicated bind folder. | Beta |
| Maintenance and evacuation | Put a server into maintenance and move its eligible workloads off one at a time, after a capacity check. | Beta |
| Recovery | Interrupted moves can be resumed or reconciled. Each workload has exactly one owner at a time, and a moved-away copy refuses to start. | Beta |

**Not planned for 1.0:** live migration, automatic failover, VMs, moving between different networks or subnets, and hardware passthrough.

## Requirements

- MOS **0.6.3-stable** on **amd64** (other versions are refused, by design)
- A mounted **ext4** pool on each server, for the plugin's identity and data
- Servers on the same LAN, each reachable at a stable address
- The MOS WebUI over **HTTPS**, and an administrator login on each server

## Install

Install on every server you want to manage.

**Check the server first (optional, changes nothing):** paste into the MOS WebUI terminal. It prints PASS, WARN or FAIL for each requirement.

```bash
curl -fsSL https://raw.githubusercontent.com/StarlightDaemon/mos-nodecontrol/main/tools/preflight.sh | bash
```

**From the MOS Hub (recommended):**

1. **Settings → System Configuration → MOS Hub Settings:** turn on the MOS Hub, add `https://github.com/StarlightDaemon/mos-nodecontrol` as a repository, save, then **Refresh**.
2. **MOS Hub → Plugins → MOS NodeControl → Install.**
3. **Plugins → MOS NodeControl → Open → Choose storage**, pick an ext4 pool, **Use pool**, wait for **Healthy**, then **Connect MOS session**.

**Or with one command** in the MOS WebUI terminal (it runs as root), then do step 3:

```bash
curl -fsSL https://github.com/StarlightDaemon/mos-nodecontrol/releases/latest/download/install.sh -o /tmp/nc-install.sh && bash /tmp/nc-install.sh
```

**Verify:** the plugin page shows **Healthy**, the version and a node ID. In the terminal:

```bash
/usr/bin/plugins/nodecontrol-ctl status
```

It prints `"status":"ok"` with the node ID and version.

More detail, including what the installer checks: [docs/INSTALL.md](docs/INSTALL.md).

## First steps

1. Install on two servers and open the plugin on both. Connect the MOS session on each.
2. On the first server, enter the second server's HTTPS address and choose **Add node**. Approve the request in the second server's window.
3. Both dashboards now show both servers and their workloads. Repeat for each additional server: trust is pairwise.
4. To control or move workloads, choose **Enable workload controls** on each server involved. **Lock workload controls** takes that access away again.

The [operator guide](docs/OPERATOR.md) covers moves, evacuation, recovery and cleanup step by step.

## Handy commands

Run these in the MOS terminal on any server. All print JSON and change nothing.

| Command | Shows |
|---|---|
| `/usr/bin/plugins/nodecontrol-ctl status` | Agent health, node ID, public key fingerprint, plugin and MOS version, pool state |
| `/usr/bin/plugins/nodecontrol-ctl peers` | Paired servers, whether each is reachable, and when it was last seen |
| `/usr/bin/plugins/nodecontrol-ctl workloads` | This server's workloads as the plugin sees them |
| `/usr/bin/plugins/nodecontrol-ctl tasks` | Recent tasks: who asked, which server ran it, the outcome |
| `/usr/bin/plugins/nodecontrol-ctl version` | Installed plugin version |
| `curl -fsSL https://raw.githubusercontent.com/StarlightDaemon/mos-nodecontrol/main/tools/preflight.sh | bash` | Requirements check (works before or after installing) |

**Cluster report:** on any dashboard choose **Download cluster report** to save a JSON snapshot of health, reachability, inventory and tasks as that server sees them. It contains no keys or passwords, which makes it the best thing to attach to a bug report.

**Logs:** the agent writes `nodecontrold.log` under `/var/log`, or under `.mos-nodecontrol/logs` on the selected pool.

## Updating and removing

- **Update:** MOS's normal plugin update check offers new releases. Updating keeps the node's identity, pairings and settings.
- **Uninstall:** use the MOS plugin list. The agent stops and the plugin files go, but the node's identity and its records stay on the pool. Reinstalling brings back the same node, so peers recognise it. To retire a server for good, remove it from its peers first.

## How it works

Each server runs a small agent (written in Go) installed by the plugin, plus the plugin page inside the MOS WebUI (Vue). The page talks to the local agent through MOS's plugin command runner. Agents on paired servers talk to each other directly over mutual TLS on a LAN address and port you choose, using identities pinned at pairing time. The plugin itself sends nothing outside your network.

Moves are offline. The source workload stops, is fenced so no normal start path can bring it back, and is packed into a compressed archive that the destination fetches and verifies. Ownership then passes to the destination through a durable, numbered handover, so an interruption at any point can be resumed without two copies ever running. Details: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). Security model: [docs/THREAT-MODEL.md](docs/THREAT-MODEL.md).

## Release plan

| Stage | Versions | Goal |
|---|---|---|
| **Early beta (now)** | 0.9.x | Install from GitHub, then test every feature on real MOS servers, from install and reboot through pairing, control, moves, failure recovery and evacuation. Fix what testing finds. |
| Release candidate | 0.99.x | All features accepted on real servers; privilege separation for the agent; clean installs, updates and removals through the MOS Hub. |
| 1.0 | 1.0.0 | Stable for everyday use on MOS 0.6.3-stable amd64. |
| Later | 1.x | Ideas: arm64, newer MOS releases, VM support, faster incremental moves on btrfs or ZFS. |

Full plan and acceptance criteria: [docs/ROADMAP.md](docs/ROADMAP.md). Changes per version: [CHANGELOG.md](CHANGELOG.md).

## Feedback and bugs

Open an issue on [GitHub](https://github.com/StarlightDaemon/mos-nodecontrol/issues). Include the MOS and plugin versions, what you did, what happened, and a cluster report if you have one. Never paste passwords, tokens, cookies or private keys.

## Building from source

Needs Git, make, Go 1.24 or newer, Node.js 20.19 or newer with npm, `dpkg-deb` and shellcheck. Use a short checkout path (the tests create Unix sockets inside it).

```bash
make test           # unit tests, shell tests, shellcheck, metadata and hygiene checks
make package        # builds dist/mos-nodecontrol_<version>_amd64.deb and the other release files
make test-package   # checks what package produced
make installer      # writes dist/install.sh (the one-command installer)
```

`make package` writes:

| File | What it is |
|---|---|
| `dist/mos-nodecontrol_<X.Y.Z>_amd64.deb` | The package MOS installs: the agent, the command the page runs, and the built page. |
| `dist/mos-nodecontrol_<X.Y.Z>_amd64.deb.md5` | Its checksum, which MOS verifies. |
| `dist/mos-nodecontrol-<X.Y.Z>-release.tar.gz` | The same files laid out the way MOS keeps an installed plugin, for inspection and side-loading. |
| `dist/SHA256SUMS` | Checksums of the three files above. |

Releases are built by GitHub Actions from a plain `X.Y.Z` tag (`.github/workflows/release.yml`).

## Repository layout

```text
agent/                      Go module: the node agent, the status command, internal packages
page/                       the MOS plugin page (Vue)
functions                   plugin hooks (bash), read by MOS from the repository root
settings.json               default plugin settings (non-secret only)
maintainer.json, plugins/   this repository's own MOS Hub listing
runtime/                    native helpers for LXC and Compose moves (Python)
packaging/                  .deb build and the one-command installer
tools/                      preflight.sh, the read-only pre-install check
docs/                       guides, design, platform notes, testing, open loops
tests/                      shell and Python tests
```

Start with [`docs/README.md`](docs/README.md). Agents and contributors: read [`AGENTS.md`](AGENTS.md) and [`CONTRIBUTING.md`](CONTRIBUTING.md) first.

## Licence

[MIT](LICENSE), Copyright (c) 2026 StarlightDaemon. No code from MOS's own repositories is included; see [`DECISIONS.md`](DECISIONS.md) D-002.
