# MOS NodeControl architecture

The foundation runs one Go agent per node. The Vue page calls the MOS plugin query API, which runs the packaged nodecontrol-ctl command. The command reads health over a restricted Unix socket. MOS reinstalls the package at boot and invokes mos_start. The installer and path evidence are in [the platform notes](mos-platform-notes.md).

## Federation protocol design

From 0.9.9 the agents find each other and pair directly; [PAIRING.md](PAIRING.md) is the protocol as built. Each node chooses one private LAN address (its cluster address) and listens there, never on a wildcard. Agents announce themselves with signed multicast packets on that interface only. To pair, the requesting agent connects to the other over TLS, both derive a short code from the two pinned keys and two committed random values, and an administrator on the receiving node compares the code and approves. A member of an existing cluster then introduces the newcomer to its other peers over the enrolled channel, unless a node has turned introductions off. The TLS handshake accepts any well-formed self-signed Ed25519 client certificate; every route except the pairing routes then requires an enrolled pin, so each request checks current membership and revocation also cuts off existing sessions. Each connection checks the validity window and negotiated protocol version. The console's signed invitations remain as a recovery path. Key rotation needs proof from the existing identity and possession of the replacement key, or a fresh enrollment if the old identity was lost.

An inventory adapter queries local MOS and projects explicit fields into a versioned response. Return node UUID, observation time, workload kind and ID, state, resource limits and pool capacity. Peers request that projection. They cannot supply a MOS API URL or shell command. The local administrator provisions local API access. Credentials stay behind the adapter. Local root actions use a separate helper with enumerated verbs, validated IDs, fixed operation roots and authenticated local callers.

## Process model

Built after 0.9.14 (D-026, [PRIVSEP.md](PRIVSEP.md)). The agent is two processes of one binary. The **main process** runs as root: settings, identity and key, state, measurements, tasks, workload operations, the local administration socket. The **network process** runs as an unprivileged numeric user with `no_new_privs`: the peer listener, discovery, pairing, introductions and every connection to another server. Everything in the federation design below that touches the LAN happens in the network process; everything that changes a workload, a fence or an authority record happens in the main process. The two meet in a closed list of typed requests. Peer requests under `/v1/control/` are received by the network process and relayed to the main process, which checks the caller against its own registry; requests to another server go the other way.

## Metrics

Each agent samples its own `/proc` and `/sys` every 10 seconds into two in-memory rings (1 hour at 10 seconds, 24 hours at 1 minute); nothing is written to disk. The enrolled-only route `GET /v1/metrics` returns the current sample, hardware facts and the history after a given sequence number. An agent asks its peers only while a local page or Dashboard card is asking it, caches each answer briefly, and marks a silent peer stale with the time it was last seen. The page reads through `nodecontrol-ctl metrics`, and a second federated module, `./Widget`, is the card MOS shows on its Dashboard. Shapes, limits and measured cost are in [CLUSTER-DASHBOARD.md](CLUSTER-DASHBOARD.md).

## State and recovery design

| Store | Contents and recovery |
|---|---|
| Boot-persistent private state, outside the plugin installation | Node identity, peer pins and revocations, compact execution fences. Enrollment requires permission enforcement. Restore or rollback of a disk requires explicit reconciliation with peers before execution. |
| Configured, verified mounted pool | SQLite task, audit and transaction journal via a pure-Go driver, WAL and synchronous=FULL. Store archives, quarantined source copies, staged imports and bounded logs on the pool. |
| Runtime directory | Socket, process lock and ephemeral job handles. On restart, rebuild pending work from durable state. |

Use a request UUID as an idempotency key bound to the requester and request contents. Journal a task before acknowledging it. Record intent before an external side effect and inspect actual workload state after a crash. Serialize transitions for each workload UUID. Missing pool, conflicting epochs or an unreadable journal disable execution. Capacity checks include staging, extraction and retained copies.

## Cold migration protocol design

1. Persist the request, acquire workload locks and check both nodes, workload features, pool identity, free space, target name, network identity and destination compatibility. Reserve a unique destination outside discovery paths.
2. Stop and verify the source. Disable every normal start path by quarantining its config and rootfs and installing a durable start gate. Persist the fence before creating the immutable artifact.
3. Produce a zstd-compressed archive with numeric owners, ACLs, xattrs and sparse metadata. Bind its length and SHA-256 to the transaction manifest. The authenticated destination fetches byte ranges against a fixed artifact identity and verifies the full result.
4. Import into empty staging with confinement, file type restrictions and size limits. Validate metadata and rewritten target config. The prepared destination stays fenced.
5. The source durably relinquishes epoch E and records the unique grant for E+1 naming the destination, workload, transaction and digest. Only then may it transmit the grant. Retries send the same grant. The destination atomically accepts it and records its new authority before starting.
6. The destination checks its start gate, starts the workload, persists its native activation receipt, then confirms activation to the source. The source persists that confirmation separately from the relinquishment. A lost response triggers reconciliation from the same durable grant. The operator verifies the application from an independent machine before authorizing retained-data removal. Source restart after relinquishment needs a new, higher-epoch transfer. Failed health verification keeps the source fenced.

Cancellation before relinquishment requires proof that the destination cannot execute and that the source still owns the epoch. Later cancellation leaves a recovery task for the operator. Locks, on-disk quarantine and monotonic authority are independent controls. Boot ordering and removal of the helper must be exercised on MOS before making an exclusivity claim.

Docker uses the same transaction protocol with a project-wide lock, quiesced services, verified volume data and explicit host-path mappings. Reconciliation must include Docker restart policies and MOS autostart. The migration wizard and maintenance planner submit tasks through the same engine.

## Authority implementation checkpoint

The internal migration ledger owns one small record per workload. A file lock serializes changes. Each change syncs the temporary record, renames it and syncs the containing private directory before returning a grant. A repeated grant also retries the directory sync. The read-only may-start check denies missing records, lock contention, wrong node IDs, malformed records and non-owner phases. A retained source needs a new transfer at a higher epoch to regain authority. The typed helper contract still requires real quarantine and stopped preparation on MOS. The test runtime and the abstract state model provide independent local checks of different parts of the protocol.

## Rough-test implementation

The console and signed browser commands enter the same typed dispatcher. A request for another node is sent once over a pinned peer connection. The receiving node journals the authenticated sender and idempotency key in SQLite and evaluates local write authority. A worker executes lifecycle requests through the loopback MOS API and reads back the workload state. Task reads and notifications carry no MOS credential.

Each administrator registers a local migration template, storage mapping, workload UUID and permitted peers. The source and destination exchange the grant intent, validated placement, manifest and acknowledgement. Archive names derive from the full intent. The source stores the task’s original epoch before fencing. A restarted task can reconcile that epoch without initiating a new move on a workload that has since returned.

LXC uses a private pre-start hook and same-filesystem quarantine. Compose uses a mandatory read-only permission-file bind on each service, then project teardown and data quarantine. MOS may reconstruct a working Compose definition from its master copy. An absent permission file blocks that start on the relinquished node. Named-volume data directories change places with empty directories atomically. Each destination installs its own approved definition and confirms the running runtime. A destination profile must exist before a source can initiate a move.
