# Using MOS NodeControl

The foundation build displays the local node ID, public fingerprint, MOS release, uptime and pool state. Open MOS NodeControl in the MOS plugin list, or run `/usr/bin/plugins/nodecontrol-ctl status` on the node. A stopped agent returns a JSON status. Use `status --strict` to make an unreachable socket fail a script.

## Read-only discovery development build

The following commands are implemented on the development branch. Use a disposable system for acceptance. Each participating administrator must have a local root console, a private identity directory and a supported MOS release. On boot media that cannot enforce key permissions, enrollment refuses to proceed. Check that the node clocks agree.

1. Set the optional `peerListen` string in each node's plugin settings to its explicitly chosen private LAN address and port. Enclose IPv6 addresses in brackets. Every node needs a stable, directly reachable address. An omitted address keeps the listener disabled.
2. In each node's local UI or status command, read its public fingerprint. Compare fingerprints with the other administrator using an authenticated channel. Copy the remote fingerprint to the shell variable `peer_pin`.
3. On each node, run `nodecontrold peers invite "$peer_pin"` and give the resulting recipient-bound invitation to that peer's administrator. It expires in ten minutes.
4. On each recipient, run `nodecontrold peers accept "$peer_pin"`, paste the incoming invitation on standard input and press Enter. The command verifies the signature, expiration, recipient and fingerprint. Each direction needs its own invitation and acceptance.
5. Start the updated agent using its normal MOS lifecycle after initial enrollment. It loads its configured address on startup. Open the plugin page or run `nodecontrol-ctl peers` from the installed plugin binary directory. Repeat enrollment for each additional pair.
6. To revoke a pin locally, run `nodecontrold peers revoke "$peer_pin"`. The server rechecks trust for every request and connection. Repeat on each node holding the retired pin. `nodecontrold peers list` displays the local registry.

The dashboard shows the last successful observation during an outage. That cache is in memory. A restart clears it. Read-only discovery currently reports node resources and the configured pool. The MOS adapter supplies workload inventory after local unlock. No remote lifecycle or migration controls are available.

## Workload inventory and tasks

Set the optional mosAPIBase setting to the verified local MOS API base, using a literal loopback address and the /api/v1 path. In the local administrator's bash console, supply a read-only credential in memory. Repeat after an agent restart.

```bash
read -rsp 'Local read-only MOS token: ' nc_read_token
echo
printf '%s\n' "$nc_read_token" | nodecontrold inventory unlock
unset nc_read_token
```

Use `nodecontrold inventory forget` to lock future reads. The adapter accepts a JSON list or a containers envelope from GET /lxc/containers and GET /docker/containers. It projects the workload name, type, state and Compose project label. An unfamiliar response shape is reported as unavailable. These contracts are fixture-tested and await confirmation on MOS.

Set logPool to a real mounted pool to enable the task journal. To submit an asynchronous read-only inventory refresh, run `nodecontrold task refresh REQUEST_UUID` with a newly generated UUID. Save the returned task ID. Repeating the same request UUID returns the same task. Run `nodecontrold task show TASK_UUID` for progress and audit events or `nodecontrold task cancel TASK_UUID` while queued. An interrupted inventory read resumes after restart. The page lists the most recent 100 local tasks.

The SQLite journal resides under .mos-nodecontrol/tasks on the selected pool. Task access becomes unavailable when that mount disappears. No MOS write token is needed for these operations.
