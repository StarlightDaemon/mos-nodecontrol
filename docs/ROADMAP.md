# Release plan

MOS NodeControl is in **early beta** (0.9.x). Every planned 1.0 feature is built and passes automated tests on the development machine and in GitHub Actions. What's missing is proof on real MOS servers. This plan says how the project gets from here to 1.0 and what each step must show.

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

### Release candidate: 0.99.x

- All seven beta steps accepted on real servers.
- **Privilege separation:** the network-facing part of the agent no longer runs as root; only a narrow local helper does. **Built, released in 0.9.15** ([PRIVSEP.md](PRIVSEP.md)); still to be accepted on real servers (the change of user, MOS's boot with two processes, an update from 0.9.14). Since then, unreleased on `main`: the network process confines itself to its own folder with Landlock where the kernel has it (OL-063), and every identity field in a request is tied to the key that sent it (THREAT-MODEL).
- Install, update and uninstall through the MOS Hub accepted, including updating while a move is unresolved.
- Survives a MOS OS update with its identity and fences intact.
- Documentation matches tested behaviour.

### 1.0.0

Stable for everyday use on MOS 0.6.3-stable, amd64: all of the above, two identical builds from the same commit, and final release notes.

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
- VM moves
- Faster incremental moves on btrfs or ZFS (shared with F-02's later snapshot copies)
- Listing in the MOS Hub's known-repositories list, so no repository URL is needed
- A NodeControl entry in the MOS sidebar (needs a change in MOS itself)
- GPU and fan readings, per-disk activity

**On hold** (not now): a witness device ([design note](proposals/F-11-witness-design-note.md), D-075). See [FUTURE-FEATURES.md](FUTURE-FEATURES.md#ideas-on-hold).

**Out of scope for the 1.x series:** automatic failover, consensus clustering, live migration and hardware passthrough.

## Where the details are

- Feature behaviour and the operator's view: [PRODUCT.md](PRODUCT.md), [OPERATOR.md](OPERATOR.md)
- How moves and ownership handover work: [ARCHITECTURE.md](ARCHITECTURE.md)
- Security model and its acceptance tests: [THREAT-MODEL.md](THREAT-MODEL.md)
- Supported configurations: [COMPATIBILITY.md](COMPATIBILITY.md)
- What local tests cover and what needs a real server: [TESTING.md](TESTING.md)
- Open questions and evidence still needed: [OPEN-LOOPS.md](OPEN-LOOPS.md)
- Version history: [../CHANGELOG.md](../CHANGELOG.md)
