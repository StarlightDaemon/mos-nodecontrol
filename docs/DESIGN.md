# Design

## Shape

NodeControl is a federation: every node is a complete MOS server that stays administered on its own. Each node runs the plugin; later versions let nodes pair and exchange information. There is no controller node, no shared storage and no consensus requirement. Because of that, an unreachable node never blocks another, and a plugin bug cannot stop a node from being a working MOS server.

## 0.0.1 components

```text
MOS WebUI ── page (Plugin.vue)
                │  POST /api/v1/mos/plugins/query  {command: "nodecontrol-ctl", args: ["status"]}
                ▼
        MOS API runs /usr/bin/plugins/nodecontrol-ctl status
                │  HTTP over a Unix socket
                ▼
        nodecontrold ── identity.json + node.key   (state directory)
                     ── nodecontrold.log           (a mounted pool, or /var/log)
```

| Piece | Where | Job |
|---|---|---|
| `functions` | `/boot/optional/plugins/nodecontrol/<X.Y.Z>/functions` | Hooks MOS calls. Version gate, start and stop the agent. |
| `nodecontrold` | `/usr/bin/nodecontrold` | The agent. |
| `nodecontrol-ctl` | `/usr/bin/plugins/nodecontrol-ctl` | Reads the agent's health for the page. The only thing MOS's query API can run. |
| Page | `/var/www/mos-plugins/nodecontrol/` | Status view. |

Everything installed under `/usr` and `/var` lives in RAM on MOS and is put back from the `.deb` at each boot. Only the node identity must outlive the boot, and it is kept in a state directory chosen so that uninstall does not delete it (DECISIONS D-006).

### Two processes (`agent/internal/privsep`)

Since 0.9.15 the agent is two processes: the root main process described below, and an unprivileged network process that it starts and supervises. Everything in this document about the local socket, identity, state and logs is the main process. [PRIVSEP.md](PRIVSEP.md) describes the split.

### Agent start-up (`agent/internal/agent`)

1. Create the run directory (`/run/mos-nodecontrol`, mode 0700) and take an exclusive lock. A second copy exits quietly.
2. Open the log file. A mounted pool when one is configured, otherwise `/var/log` with a warning in the health output.
3. Open the health socket. From this moment `nodecontrol-ctl status` answers, with status `starting`.
4. In the background, load or create the node identity. If the state directory is under `/mnt/<pool>` and that pool is not mounted yet, wait with backoff instead of creating the directory in RAM. A corrupt identity is reported and never regenerated.
5. On SIGTERM or SIGINT: stop the server, remove the socket, exit 0. SIGHUP reopens the log file.

The agent holds no network sockets and never calls out. Nothing in start-up depends on the network.

### Node identity (`agent/internal/identity`)

`identity.json` holds the node's UUID (version 4), its public key and its creation time. `node.key` holds the private key (PKCS#8 PEM, mode 0600). First setup stages a public record privately, writes the key exclusively, checks the pair and commits the record last (D-130). Both files are read through verified descriptors. The health report shows the node id and the SHA-256 fingerprint of the public key, which paired nodes pin.

### Health report (`agent/internal/health`)

JSON with: `status` (`ok`, `starting`, `degraded`), `plugin_version`, `node_id`, `public_key_fingerprint`, `started_at`, `uptime_seconds`, `mos_version`, `mos_compatible`, `pool` (name and mount state), `identity` (state and any error), `log` (path and whether it is the RAM-backed fallback) and `warnings`. Unknown values are `null`, never invented.

## Where later milestones plug in

These are design intentions from the planning documents, not implemented.

| Milestone | Adds | Fits here |
|---|---|---|
| 0.0.2 | Node pairing with mutual TLS (pinned peer certificates), remote inventory, capability exchange. | A new `internal/peers` package. The identity keypair becomes the basis of the TLS certificate; the fingerprint is already published. A TCP listener is added then, and the Unix socket stays for local use. |
| 0.0.3 | Portable LXC export, transfer and verification. An immutable archive is fetched over mutual TLS with HTTP range requests and checked with SHA-256; ACLs, xattrs and numeric ownership are preserved. | A storage adapter behind an interface, a transfer component reusing the pairing channel, staging space in a pool. |
| 0.0.4 | Transactional fencing: a durable authority record with a workload UUID and an epoch counter; the source is fenced before authority is granted; crash recovery and failure injection. | A transaction engine with a durable journal. SQLite is introduced here, with state and journal in a pool. |
| 0.1.0 | A verified offline move of one privileged, directory-backed LXC container between two nodes. | An LXC adapter on top of the engine. |

Design rules to keep that room open:
- The transaction engine must not know about LXC, so Docker and VM adapters can reuse it.
- Nothing may release a fence on its own: not an uninstall, an update, an OS update or an agent restart (`functions` already follows this). Since D-077 the LXC start check also keeps deciding after an uninstall, with a kept copy of the decision program, so a container this server owns is not stranded either.
- Bulk data and journals go on a pool, never on the boot disk or in RAM-backed paths.
- The plugin's settings API carries non-secret settings only; keys, pairing secrets and journals live in protected storage.
- Do not exchange MOS administrator tokens between nodes. Agents talk to each other over their own authenticated channel.
