# Release plan

MOS NodeControl is in **early beta** (0.9.x). The beta moves selected LXC containers and Compose projects. The expanded 1.0 target requires additional engineering and MOS acceptance. The seven existing beta checks below remain necessary.

## Principles

- A feature counts as done only when it works on real MOS servers, not just in tests or simulations. Local tests, GitHub CI and real-server results are recorded separately.
- **One rule blocks every release: a workload must never run on two servers at once.** A single observed double start stops all move-related releases until it is understood and fixed.
- A missing observation leaves its item open; nothing is assumed.
- Releases are plain `X.Y.Z` tags built by GitHub Actions. GitHub pre-releases are never used, because MOS offers the newest listed release as an update even when it's marked pre-release.

## Stages

### Early beta: 0.9.x (now)

Goal: install from GitHub and test every feature on real MOS 0.6.3-stable servers, in this order. Each step must pass before the next starts. Fixes ship as new 0.9.x releases.

| Step | What is tested | Must show |
|---|---|---|
| 1. Install and basics | Install from the MOS Hub and with the one-command installer; health; the plugin page; reboots; uninstall and reinstall | The agent starts at boot on its own, MOS's boot finishes cleanly, and the node ID never changes |
| 2. Pairing | Three servers find each other and are paired with two Pair and two Approve clicks; the cluster dashboard and the MOS Dashboard card; removing a server; a non-admin MOS user | Every server lists the other two; codes match; all dashboards agree; a removed server is cut off; non-admins see nothing |
| 3. Remote control | Start, stop and restart LXC, Docker and Compose workloads from another server | One action and one task per request; locked servers refuse |
| 4. LXC move | Move a container, check it from a third machine, try every way to start the old copy | Data and network identity intact; the old copy never starts |
| 5. Compose move | Move a stack with a named volume and a bind folder | Data intact in both; the old stack never starts |
| 6. Failure and recovery | Cut the network mid-move, interrupt the handover, fill the disk, reboot in each order, restart the agent | Every interrupted move can be resumed or reconciled; never two running copies |
| 7. Evacuation and lifecycle | Evacuation that doesn't fit and one that does; removing retained data; updating mid-move; a late-mounting pool | Reports match what happened; fences and identity survive every step |

**Where the seven steps stand (2026-12-20).** From the records of every round on test servers (MOS 0.6.4-stable, three servers). The version in brackets is the newest one a point was seen with. At no reading in any round did a workload run on two servers.

| Step | Seen on test servers | Left |
|---|---|---|
| 1. Install and basics | A fresh install with the one-command installer (0.9.14); updates in place, the newest with the released installer (0.9.27); reboots, the agent starting at boot, the node ID unchanged (0.9.25, 0.9.26); a clean MOS boot log (0.9.23). | An install from the MOS Hub on MOS 0.6.4 (reported once, for 0.9.8 on MOS 0.6.3); MOS's own uninstall followed by a reinstall. |
| 2. Pairing | Discovery, pairing with matching codes, removing a link and pairing again, the MOS Dashboard card (0.9.14, 0.9.15); the cluster dashboard (0.9.23). Removing a link on one server removed it on both; the removed server's page then offered the other server neither as a destination nor as a server to act on; pairing again with compared codes worked at the first try (0.9.26). A read-only status request succeeded, was refused after the receiver revoked the link while the sender still had its pin, and succeeded again after pairing (0.9.27). | A non-administrator MOS user. |
| 3. Remote control | Start, stop and restart of an LXC container, a Docker container and a Compose project from another server, one task per request (0.9.26); a plan and a Resume refused by a locked server (0.9.26, 0.9.23); for an owner whose workload controls are locked, the other server's page offers no Start, Stop or Restart and says where to enable them (0.9.26). A remote Docker Start and Stop each created one successful task and matching Activity entries on both servers (0.9.27). | Nothing known. |
| 4. LXC move | Moves there and back with the data unchanged (0.9.26); `may-start` and `lxc-start` refusing on the old server (0.9.23); after a move, a reboot of the old server and then of the new one: the old server's start check still refuses, and the new server's autostart starts the container (0.9.26). | A check of the moved container's network identity from a third machine; a MOS backup restored on the old server. |
| 5. Compose move | A project with a named volume (0.9.26) and one with a bind folder (0.9.25), data unchanged; the old owner's boot with autostart on created no container (0.9.25); a project that uses another container's network is not offered a move, and the plan names the tie (0.9.26); a project whose container MOS's boot autostart had made without MOS's labels moved there and back, and came out with the labels (0.9.26); one project with a named volume and a bind folder moved there and back with both unchanged (0.9.27). Native Compose and MOS Start both refused on the former owner while the new owner was stopped. Neither started a container (0.9.27). | No outstanding check for this step. |
| 6. Failure and recovery | A restart of the plugin during the transfer, on the source (0.9.26) and on the destination (0.9.23), each finished with **Resume interrupted move**; reboots after a move in each order (0.9.23). A normal reboot during a move (0.9.26, three tries, a watch reading every few seconds on every server): a reboot of the source, twice, let the running move finish before the server went down; a reboot of the destination as the move began made the move refuse before anything was stopped. No move was left interrupted. An interruption at the hand-over itself (0.9.26): the destination's plugin restarted just after ownership had passed; the workload ran on neither server until **Resume interrupted move** on the source finished the move. A start that failed on the destination (0.9.26): a Compose project moved to a server where its published port was taken did not start there and ran on no server; Resume finished the move once the port was free. A restart of all three servers at the same moment with the start-up grace on raised no "not answering" notice (0.9.26). On 0.9.27 a plugin restart after ownership passed but before the start permit was present required the destination session to be restored before Resume. An address-unspecified port conflict failed at activation with reason `port`. Resume worked after the port was freed. Both data markers survived each round trip. A stopped LXC also recovered after both plugin restart cases. The source marked the failed and interrupted tasks for Resume, then cleared the mark when the transfer finished. All start checks refused between relinquishment and acceptance (OL-085). | A network cut or power loss, a pool filling during transfer, a failure inside the native start itself and a failed LXC start. |
| 7. Evacuation and lifecycle | An evacuation that fitted, interrupted once and finished by starting it again, and one that did not fit and moved nothing (0.9.23). On 0.9.27 a blocked preview completed, the evacuation moved nothing, and a separate evacuation moved three workloads. Removal of one retained Compose bundle and archive left the owner’s data intact. | An update during an unresolved move and a late or missing pool. |

**Private 0.9.28.** The installer retry and reboot kept the identity and links. Former-owner Compose rows offered Stop alone. The LXC backup warning appeared and editing the bind folder cleared a blocked plan. This version is reserved and will not be published.

**Next public beta target is 0.9.30.** Reserve 0.9.29 for private acceptance. Repeat the mixed storage and direct return checks on the exact build. Verify live archive counts, invalidation of a ready plan on resource changes, a report with status unavailable and Resume guidance for each interruption. See OL-085 through OL-087 in [OPEN-LOOPS.md](OPEN-LOOPS.md).

### Release candidate: 0.99.x

- All seven beta steps accepted on real servers.
- Every [migration milestone](#workload-migration-priorities) accepted for the advertised configurations, including live moves on compatible hosts.
- **Privilege separation:** the network-facing part of the agent no longer runs as root; only a narrow local helper does. **Built, released in 0.9.15** ([PRIVSEP.md](PRIVSEP.md)); seen on test servers: the change of user and MOS's boot with two processes (0.9.23), and the update from 0.9.14. Released since (0.9.21): the network process confines itself to its own folder with Landlock where the kernel has it (OL-063; the kernel of MOS 0.6.4 has none, so it does nothing there), and every identity field in a request is tied to the key that sent it (THREAT-MODEL; local tests only).
- Install, update and uninstall through the MOS Hub accepted, including updating while a move is unresolved.
- Survives a MOS OS update with its identity and fences intact.
- Documentation matches tested behaviour.

### 1.0.0

Verify the exact candidate on every advertised MOS configuration. Require two identical builds from the same commit, an independent installation check and final release notes.

## Workload migration priorities

These milestones extend the earlier beta scope. See the [workload move plan](proposals/OL-088-workload-moves.md) and [open evidence](OPEN-LOOPS.md#engineering-follow-ups).

| Milestone | Evidence required for acceptance |
|---|---|
| 1. Enrollment and permissions | Verify administrators and non-administrators. Pair only selected servers, close enrollment, limit each link, revoke it and verify the result. Review stored data, transport, updates, backups, logs and diagnostic exports. |
| 2. One move from any dashboard | D-150 adds a read-only VM capacity comparison from the source. D-151 rechecks each planned placement during an evacuation. Verify changes between transfers on installed nodes. From a third node, choose source and destination. Review every network and storage mapping, capacity, return route and exclusion. Reject changed plans and overlapping moves. Close the page, reopen the same task elsewhere and verify progress, owner, data, network and application. |
| 3. Destination preparation | D-113 previews a bridge, ext4 mount or new pool locally. D-154 compares saved port assignments with live use and separates untagged and tagged requests. D-149 matches saved ext4 pools to the device and mounted filesystem. D-152 checks the reported mounts against the kernel and explains additional users of a filesystem. Qualify a native provider for each operation. Require separate local administrator approval for each host change. Verify connectivity, recovery, rollback and data isolation before a new move review. |
| 4. Offline transfers and recovery | Move and return supported LXC, Compose, standalone Docker and stopped VMs. Keep stopped workloads stopped by default. Cover interrupted copies, interrupted activation, a returning old owner, backup restoration and an onward move to a third server. For VMs, test service restarts and missed process exits with the start restriction in force. |
| 5. Live virtual machines | Verify compatibility and preserve a running guest, a client session and disk writes across a live move. Prove local disk transfer and shared storage ownership separately. Test loss of connectivity before and after handover. Never shut down as a fallback. |
| 6. Release qualification | Repeat mixed evacuation, install, upgrade, removal and recovery on the candidate. Record supported configurations, refusals, security results and build reproducibility. |

No transfer counts as verified until the old owner is prevented from starting, the expected guest state and data are checked independently, and cleanup eligibility is clear. A lost connection never authorizes another owner.

## After 1.0 (plans and ideas, not commitments)

**Planned** (chosen 2026-12-05; plans in [FUTURE-FEATURES.md](FUTURE-FEATURES.md)), in the suggested order:

| ID | Feature |
|---|---|
| F-04 | Cluster activity timeline and audit, including who approved which pairing. **Brought forward and built on 2026-12-05** (D-027); waits for a check on real servers. |
| F-01 | Alerts when nobody is watching: a server offline or back, limits on readings, through MOS notifications. **Brought forward and built on 2026-12-05** (D-030, [ALERTS.md](ALERTS.md)); waits for a check on real servers. |
| F-05 | Saved metrics history on the selected pool, and export to outside monitoring. **Brought forward and built on 2026-12-05** (D-031: 7 and 90 days, a file export without a port); waits for a check on real servers. |
| F-06 | Storage health across the cluster: SMART, SnapRAID parity state, pool-full forecast. **Built on 2026-12-08** (D-063) from MOS's own files; waits for a check on real servers. |
| F-03 | Version and update coordinator: versions of every server, MOS support warnings, guided rolling updates. **Phase 1 (versions at a glance) brought forward and built on 2026-12-06** (D-033); phases 2 and 3 (a guided rolling update; the update itself through MOS) built on 2026-12-08 (D-070). |
| F-02 | Standby copies of chosen workloads and "Recover here" when a server is lost. **2026-12-08 (D-072):** not built; a [design note](proposals/F-02-standby-design-note.md) says which MOS start path a start gate cannot cover (Docker restart policies after a power cut). |

**Built on 2026-12-08 from ideas on hold or open items** (each waits for a check on real servers): link hints and removal suggestions (OL-027, D-066); placement tags and workload rules (F-09, D-067); per-workload CPU and memory, and destination suggestions in the move plan (F-10, D-068); remote maintenance of a linked server: update MOS NodeControl, restart, shut down (OL-057, D-069); Wake-on-LAN for a linked server (F-08, D-071); one Compose project deployed to several servers (F-12, D-073); a cluster terminal of named read-only commands (OL-056, D-074). Standby copies (F-02) ended as a design note (D-072).

**Other ideas:**

- arm64 packages
- Newer MOS releases, each validated before it is accepted
- Faster incremental moves on btrfs or ZFS (shared with F-02's later snapshot copies)
- Listing in the MOS Hub's known-repositories list, so no repository URL is needed
- A NodeControl entry in the MOS sidebar (needs a change in MOS itself)
- GPU and fan readings, per-disk activity

**On hold** (not now): a witness device ([design note](proposals/F-11-witness-design-note.md), D-075). See [FUTURE-FEATURES.md](FUTURE-FEATURES.md#ideas-on-hold).

**Separate work after 1.0.** Automatic failover requires its own design for membership, arbitration and reliable fencing. Managed recovery remains mandatory for 1.0. Unsupported hardware passthrough blocks migration.

## Where the details are

- Feature behaviour and the operator's view: [PRODUCT.md](PRODUCT.md), [OPERATOR.md](OPERATOR.md)
- How moves and ownership handover work: [ARCHITECTURE.md](ARCHITECTURE.md)
- Security model and its acceptance tests: [THREAT-MODEL.md](THREAT-MODEL.md)
- Supported configurations: [COMPATIBILITY.md](COMPATIBILITY.md)
- What local tests cover and what needs a real server: [TESTING.md](TESTING.md)
- Open questions and evidence still needed: [OPEN-LOOPS.md](OPEN-LOOPS.md)
- Version history: [../CHANGELOG.md](../CHANGELOG.md)
