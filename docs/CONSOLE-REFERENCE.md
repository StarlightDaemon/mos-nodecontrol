# Using MOS NodeControl

For the current graphical workflow, follow the [operator guide](OPERATOR.md). The instructions below describe the earlier 0.0.2 lab build and its console tools.


The plugin displays the local node ID, public fingerprint, MOS release, uptime and pool state. Open MOS NodeControl in the MOS plugin list, or run `/usr/bin/plugins/nodecontrol-ctl status` on the node. A stopped agent returns a JSON status. Use `status --strict` to make an unreachable socket fail a script.

## Pairing and discovery

Since 0.9.9 the page pairs servers by itself (see the [operator guide](OPERATOR.md)). The same actions exist on the root console for a server whose page is unavailable:

| Command | Does |
|---|---|
| `nodecontrol-ctl discovered` | Lists servers heard on the LAN (read-only). `discovered refresh` asks them to answer now. |
| `nodecontrol-ctl pairing` | Lists waiting pairing requests and their codes (read-only). |
| `nodecontrol-ctl metrics local` | This server's live figures (with `workload_usage`, each workload's CPU and memory; D-068) and last hour of history (read-only; `--res coarse` for 24 hours, `--res 5m` for 7 days, `--res 1h` for 90 days). |
| `nodecontrol-ctl alerts` | The notification settings of this server, what is active now, and whether this server is the one that sends offline notices, as JSON (read-only). Settings are changed on the page. |
| `nodecontrol-ctl activity cluster` | The activity record of this server and every paired one, as JSON (read-only). `activity local` asks only this server; `--since CURSOR` continues from an earlier answer's `cursor`. |
| `nodecontrol-ctl remote` | Which maintenance actions linked servers may ask this server for (update, restart, shutdown), as JSON (read-only; D-069). Change them on the page under Manage → This server. |
| `nodecontrol-ctl terminal` | Whether linked servers may run the cluster terminal's read-only commands here, and the list of commands, as JSON (read-only; D-074). Change the setting on the page under Manage → This server. |
| `nodecontrol-ctl deploy` | Whether linked servers may deploy Compose projects here, and the deploy this server is sending or last sent with each server's answer, as JSON (read-only; D-073). Change the setting on the page under Manage → This server. |
| `nodecontrol-ctl placement` | This server's placement tags, its workload rules and each linked server's tags (null when it did not answer), as JSON (read-only; D-067). Set them on the page under Manage → Moves → Placement tags. |
| `nodecontrol-ctl suggestions` | Removal suggestions from linked servers waiting on this server, as JSON (read-only; D-066). Answer them on the page under Manage → Linked servers. |
| `nodecontrol-ctl storage cluster` | Storage health of this server and every paired one, as JSON (read-only): disks from MOS's smartd, SnapRAID state per pool, pool-full forecast. `storage local` asks only this server (D-063). |
| `nodecontrol-ctl metrics cluster --current` | Live figures for this server and every paired one (read-only). `metrics node ID` asks for one server. |
| `nodecontrold gates` | The LXC start checks on this server: workload ID, container name, whether this server may start it now (`may-start-here`), and the form of the check (`current`, `old`, `unknown`). Read-only; see [Uninstalling](INSTALL.md#uninstalling). |
| `nodecontrold pair list` | Servers found, requests and codes. |
| `nodecontrold pair scan` | Tries every address of the LAN once for servers that do not announce. |
| `nodecontrold pair all` | Asks every unpaired server found. `pair list` then shows each request and its code. |
| `nodecontrold pair lock`, `pair unlock` | Close pairing immediately or open it for at most ten minutes. Automatic introductions require separate opt-in. |
| `nodecontrold pair request ADDRESS` | Asks the server at ADDRESS to pair. `pair list` then shows the request and its code. |
| `nodecontrold pair approve ID`, `decline ID`, `cancel ID` | Answers or withdraws a request. Compare the code first. |

The signed-invitation procedure below still works and needs no network discovery.

The following commands are implemented on the development branch. Use a disposable system for acceptance. Each participating administrator must have a local root console, a private identity directory and a supported MOS release. On boot media that cannot enforce key permissions, enrollment refuses to proceed. Check that the node clocks agree.

1. Set the optional `peerListen` string in each node's plugin settings to its explicitly chosen private LAN address and port. Enclose IPv6 addresses in brackets. Every node needs a stable, directly reachable address. An omitted address keeps the listener disabled.
2. In each node's local UI or status command, read its public fingerprint. Compare fingerprints with the other administrator using an authenticated channel. Copy the remote fingerprint to the shell variable `peer_pin`.
3. On each node, run `nodecontrold peers invite "$peer_pin"` and give the resulting recipient-bound invitation to that peer's administrator. It expires in ten minutes.
4. On each recipient, run `nodecontrold peers accept "$peer_pin"`, paste the incoming invitation on standard input and press Enter. The command verifies the signature, expiration, recipient and fingerprint. Each direction needs its own invitation and acceptance.
5. The agent reads its address at startup. Apply settings changes through the normal MOS lifecycle. Accepting or revoking a peer reloads the running listener. The last revocation closes it. Open the plugin page or run `nodecontrol-ctl peers` from the installed plugin binary directory. Repeat enrollment for each additional pair.
6. To revoke a pin locally, run `nodecontrold peers revoke "$peer_pin"`. The server rechecks trust for every request and connection. Repeat on each node holding the retired pin. `nodecontrold peers list` displays the local registry. `accept` and `revoke` leave a note in `activity-pending.jsonl` in the state folder; the agent writes it into the Activity view (actor: console) when it starts or reloads its links, then removes the file (at most 64 notes wait; beyond that the change is made but not recorded, and the command says so).

The dashboard shows the last successful observation during an outage. That cache is in memory. A restart clears it. Read-only discovery currently reports node resources and the configured pool. The MOS adapter supplies workload inventory after local unlock. Use the node controls panel to inspect history, approve a browser session and submit operations.

## Workload inventory and tasks

Set the optional mosAPIBase setting to the verified local MOS API base, using a literal loopback address and the /api/v1 path. In the local administrator's bash console, supply a read-only credential in memory. Repeat after an agent restart.

```bash
read -rsp 'Local read-only MOS token: ' nc_read_token
echo
printf '%s\n' "$nc_read_token" | nodecontrold inventory unlock
unset nc_read_token
```

Use `nodecontrold inventory forget` to lock future reads. The adapter accepts a JSON list or a containers envelope from GET /lxc/containers and GET /docker/containers/json?all=1 and GET /docker/mos/compose/stacks. It projects the workload name, type, state and Compose project label. An unfamiliar response shape is reported as unavailable. These contracts are fixture-tested and await confirmation on MOS.

Set logPool to a real mounted pool to enable the task journal. To submit an asynchronous read-only inventory refresh, run `nodecontrold task refresh REQUEST_UUID` with a newly generated UUID. Save the returned task ID. Repeating the same request UUID returns the same task. Run `nodecontrold task show TASK_UUID` for progress and audit events or `nodecontrold task cancel TASK_UUID` while queued. An interrupted inventory read resumes after restart. The page lists the most recent 100 local tasks.

The SQLite journal resides under .mos-nodecontrol/tasks on the selected pool. Task access becomes unavailable when that mount disappears. No MOS write token is needed for these operations.

## Resume an interrupted transfer

On the source, read `nodecontrold control local status` and check the workload ID, recorded destination, phase and original transaction. Verify the runtime on both servers and correct the reported problem. A local administrator can then use `nodecontrold control local resume-move WORKLOAD_ID DESTINATION_ID TRANSACTION_ID REQUEST_ID` with a fresh request UUID. A changed or completed transaction is refused. Never substitute a new move for a failed Resume.

## Offline placement checks

The local helper accepts proposed placement facts as JSON on standard input. Run `nodecontrold preflight` for one move. It returns an eligibility boolean and the reasons for rejection. The caller must refresh these facts, reserve resources and establish execution authority before any actual move. For example, a request with the following shape can be piped from a file.

```json
{
  "source_id":"00000000-0000-4000-8000-000000000001",
  "source_mos":"0.6.3-stable",
  "destination_name":"example",
  "workload":{
    "id":"00000000-0000-4000-8000-000000000003","kind":"lxc","name":"example",
    "architecture":"amd64","required_cpu":[],"memory_bytes":268435456,
    "archive_bytes":1048576,"expanded_bytes":4194304,"network":"guest",
    "mac":"02:00:00:00:00:01","privileged":true,"backing":"directory","features":[]
  },
  "destination":{
    "id":"00000000-0000-4000-8000-000000000002","mos":"0.6.3-stable",
    "architecture":"amd64","cpu":[],"pool":"tank","filesystem":"ext4","mounted":true,
    "available_memory_bytes":536870912,"available_pool_bytes":10485760,
    "accepting_workloads":true,"workload_names":[],"macs":[],"networks":["guest"]
  }
}
```

For an evacuation preview, run `nodecontrold evacuation-plan`. Supply source_id, source_mos, a workloads array and a destinations array using the same records. The planner tries destinations in the order supplied, reserves space, memory, names and MACs in the proposed plan and marks subsequent moves skipped after the first blocked guest.

Run `nodecontrold verify-archive LENGTH SHA256 FILE` to check an already prepared artifact against its manifest. Successful verification exits zero. For an executable placement check and offline cutover, follow the [workload migration guide](ROUGH-TEST.md).
