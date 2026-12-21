# MOS NodeControl

Manage several [MOS](https://github.com/mos-nas) servers from one dashboard, and move workloads between them.

> **Early beta.** Use test machines only. See the [release checklist](docs/ROADMAP.md) for results on MOS 0.6.4 and the checks still open. Unofficial; not affiliated with the MOS project.

**Needs:** MOS 0.6.3-stable or 0.6.4-stable on amd64, a mounted ext4 pool, and servers on the same LAN.

## Install

On each server, in the MOS WebUI:

1. Open **MOS Hub**, choose the **⋮** menu at the top right → **Repositories**, and add this repository:

   ```text
   https://github.com/StarlightDaemon/mos-nodecontrol
   ```

2. Find **MOS NodeControl** in the MOS Hub and choose **Install**.
3. **Plugins → MOS NodeControl → Open → Open over HTTPS** (accept the browser's certificate warning) **→ Choose storage → Use pool → Connect MOS session.**

Done when the page shows **Healthy**, the version and a node ID.

Once servers are paired, **Plugins → MOS NodeControl** opens on a cluster view with live CPU, memory, network and pool numbers for every server, and MOS's own **Dashboard** gets a **MOS NodeControl** card.

<details>
<summary>Prefer the terminal? One command instead of steps 1 and 2</summary>

Paste into the MOS WebUI terminal, then do step 3:

```bash
curl -fsSL https://github.com/StarlightDaemon/mos-nodecontrol/releases/latest/download/install.sh -o /tmp/nc-install.sh && bash /tmp/nc-install.sh
```

</details>

<details>
<summary>Check a server before installing</summary>

Read-only. Prints PASS, WARN or FAIL for each requirement:

```bash
curl -fsSL https://raw.githubusercontent.com/StarlightDaemon/mos-nodecontrol/main/tools/preflight.sh | bash
```

</details>

## Pair your servers

1. Open **MOS NodeControl** on every server and choose **Connect MOS session**. Each server picks its cluster address by itself. Under **Manage → Pairing**, choose **Unlock pairing (10 min)** on both ends.
2. Under **Servers on this network**, choose **Pair** beside one server, or tick the servers you recognize, review their addresses and choose **Pair selected**. Each server gets its own code.
3. Open the other server's own MOS page. Check the code against the first screen and choose **Codes match · Approve** there. Decline requests you did not initiate or whose codes differ.
4. When the group is complete, choose **Lock pairing** on each server. To add a server later, unlock pairing on both ends first.
5. Links initially share identity and health. On each host, use **Manage → Linked servers → Review permissions** to choose which peers can see inventory and operate workloads. Review existing links after upgrading too. To move workloads, grant workload access in both directions and choose **Enable workload controls** on each participating host.

Full walkthrough: [operator guide](docs/OPERATOR.md).

---

<details>
<summary><b>Features</b></summary>

| Feature | What you get |
|---|---|
| Cluster dashboard | Live CPU, memory, load, network, temperature and pool space for every paired server, with 1-hour and 24-hour history; a card on MOS's Dashboard |
| Server view | One server in detail: hardware, per-core use, history charts, disks, pools and workloads |
| Pairing | Open a ten-minute window on both servers, select the intended peers and compare codes. Enrolled links use mutual TLS with pinned identities. |
| Remote control | Start, stop and restart LXC, Docker and Compose workloads, with task history |
| Move LXC | Offline move of a container to another server; the original stays fenced until you remove it |
| Move Compose | Offline move of a stack with its named volumes and a bind folder |
| Evacuation | Maintenance mode and one-by-one moves off a server, after a capacity check |
| Recovery | Resume the recorded transfer on the source and check which server can start the workload |

The current beta moves supported LXC containers and Compose projects. The [1.0 release gates](docs/ROADMAP.md#workload-migration-priorities) also require live VM migration on compatible hosts, offline VM moves, portable standalone Docker containers and separately approved destination setup. Automatic failover remains a later project.

</details>

<details>
<summary><b>The cluster dashboard</b></summary>

- **Dashboard card.** MOS's own Dashboard shows a **MOS NodeControl** card: how many servers are online and a CPU and memory bar for each. **Open MOS NodeControl** leads to the page.
- **Cluster.** A summary of the whole group, one chart with a line per server, and a card per server. Choose a card to open that server.
- **Node.** System and processor facts, history for CPU, load, memory and network, disks, pools and workloads of one server.
- **Manage.** Setup, pairing, workload controls, moves and task history.

Each server measures itself every 10 seconds and keeps one hour at that detail and 24 hours at one point a minute, in memory only: nothing is written to disk, and history starts again when the plugin restarts. Servers exchange these numbers only over their paired, encrypted link and only while someone has the page or the Dashboard open. What a paired server can see is listed in the [security overview](docs/SECURITY.md). A server still on an older version shows fewer numbers and a note to update it.

MOS's sidebar cannot be extended by a plugin, so there is no NodeControl entry there. Details: [cluster dashboard](docs/CLUSTER-DASHBOARD.md).

</details>

<details>
<summary><b>Handy commands</b></summary>

Read-only, run in the MOS terminal:

| Command | Shows |
|---|---|
| `/usr/bin/plugins/nodecontrol-ctl status` | Health, node ID, versions, pool |
| `/usr/bin/plugins/nodecontrol-ctl peers` | Paired servers and when each was last seen |
| `/usr/bin/plugins/nodecontrol-ctl discovered` | MOS NodeControl servers heard on this network |
| `/usr/bin/plugins/nodecontrol-ctl pairing` | Pairing requests waiting in either direction, with their codes |
| `/usr/bin/plugins/nodecontrol-ctl workloads` | This server's workloads |
| `/usr/bin/plugins/nodecontrol-ctl metrics local` | This server's live numbers and last hour of history |
| `/usr/bin/plugins/nodecontrol-ctl metrics cluster --current` | Live numbers for every paired server |
| `/usr/bin/plugins/nodecontrol-ctl tasks` | Recent tasks and outcomes |

**Support report** — choose **Manage → This server → Preview redacted report**. Review the contents before saving or sharing. Keep private diagnostics and copied page text out of public issues.

**Logs:** `nodecontrold.log` in `/var/log`, or in `.mos-nodecontrol/logs` on the selected pool.

</details>

<details>
<summary><b>Updating and removing</b></summary>

- **Update:** MOS's plugin update check offers new releases. Identity, pairings and settings are kept.
- **Uninstall:** from the MOS plugin list. The node's identity stays on the pool, so reinstalling brings back the same node. The LXC start checks stay too and keep deciding, so a container this server gave away does not start here again ([INSTALL.md](docs/INSTALL.md#uninstalling) says what stays and how to remove it all). To retire a server, remove it from its peers first.

</details>

<details>
<summary><b>How it works</b></summary>

Each server runs a small Go agent and the plugin page (Vue) in the MOS WebUI. Paired agents talk directly over mutual TLS on your LAN; the plugin sends nothing outside your network.

Moves are offline: the source stops and is fenced so it can't restart, the destination fetches and verifies a compressed archive, and ownership passes through a durable, numbered handover. An interruption can be resumed without two copies ever running.

More: [architecture](docs/ARCHITECTURE.md) · [security overview](docs/SECURITY.md) · [threat model](docs/THREAT-MODEL.md)

</details>

<details>
<summary><b>Release plan</b></summary>

| Stage | Goal |
|---|---|
| **0.9.x beta (now)** | Test every feature on real MOS servers and fix what's found |
| 0.99.x candidate | All features accepted; agent no longer runs fully as root; Hub install, update and removal accepted |
| 1.0 | Verified moves and managed recovery on the supported MOS configurations |
| Later | Automatic failover evaluation, additional architectures and storage backends |

Details: [roadmap](docs/ROADMAP.md) · [changelog](CHANGELOG.md)

</details>

<details>
<summary><b>Building from source</b></summary>

Needs Git, make, Go 1.24+, Node.js 20.19+ with npm, `dpkg-deb` and shellcheck. Use a short checkout path (the tests create Unix sockets inside it).

```bash
make test           # all tests and checks
make package        # builds the .deb and release files in dist/
make test-package   # checks the package
make installer      # writes dist/install.sh
```

Releases are built by GitHub Actions from a plain `X.Y.Z` tag. Contributors: read [AGENTS.md](AGENTS.md) and [CONTRIBUTING.md](CONTRIBUTING.md). Docs index: [docs/README.md](docs/README.md).

</details>

---

**Bugs and feedback:** [GitHub issues](https://github.com/StarlightDaemon/mos-nodecontrol/issues). Include MOS and plugin versions and a cluster report; never paste passwords, tokens or keys.

**Licence:** [MIT](LICENSE). No MOS code is included ([DECISIONS.md](DECISIONS.md) D-002).
