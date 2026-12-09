# Future features: plans for after 1.0

Plans for features that come **after 1.0**, plus the ideas on hold and the research behind both. These are plans, not commitments or decisions. Nothing here is built. A plan becomes work only when the maintainer schedules it, and each one gets its own decision record (`DECISIONS.md`) and handoff when it starts.

Written on 2026-12-05. The maintainer chose which ideas are planned and which wait.

## Where this fits

1.0 comes first. Every item below waits until the [release plan](ROADMAP.md) is complete, above all lab steps 3 to 7 (remote control, moves, failure recovery, evacuation), because several plans reuse the move machinery and must not build on code that hasn't been proven on real servers.

Each plan has to keep the project's fixed rules:

| Rule | Source | Effect on these plans |
|---|---|---|
| No controller node; any server can show the cluster | D-024 §1, `DESIGN.md` | No plan adds a central collector, scheduler or database. Data stays with the server that owns it and is merged by whichever page asks. |
| A workload never runs on two servers at once | `ROADMAP.md` principles | F-02 (standby copies) carries most of the risk and is gated on it. |
| No automatic failover in 1.x | D-024 §2, §3 | F-02 recovery is always started and confirmed by a person (layer 2), never by the servers themselves. |
| Nothing leaves the LAN; no new outward connections | `SECURITY.md` | Any plan that would reach the internet (F-03 release check) is opt-in and needs its own decision. |
| No routine writes to the boot disk | D-021, `DESIGN.md` | Saved history, journals and copies go on the selected pool only. |
| Settings are optional and non-secret | D-012, OL-019 | Every new setting has a safe default, because MOS doesn't copy `settings.json` on update. |
| Paired servers are partly trusted; what they send is cleaned | D-021, `SECURITY.md` | Every new route has a fixed, reviewed field list and size caps, like `/v1/metrics`. |

## Summary

| ID | Feature | Size | Depends on | Open loop |
|---|---|---|---|---|
| F-01 | [Alerts when nobody is watching](#f-01-alerts-when-nobody-is-watching) | Medium | F-04 for its record; a D-021 exception | OL-041 |
| F-02 | [Standby copies and "Recover here"](#f-02-standby-copies-and-recover-here) | Large | 1.0 moves accepted; F-04; a decision on the boot-time start check. **2026-12-08 (D-072):** not built; [design note](proposals/F-02-standby-design-note.md): Docker restart policies at daemon start are a start path no gate of this plugin covers | OL-042 |
| F-03 | [Version and update coordinator](#f-03-version-and-update-coordinator) | Medium | Evacuation accepted (lab step 7) | OL-043 |
| F-04 | [Cluster activity timeline and audit](#f-04-cluster-activity-timeline-and-audit) | Small to medium | Nothing new | OL-044 |
| F-05 | [Saved history and metrics export](#f-05-saved-history-and-metrics-export) | Medium | Nothing new | OL-045 |
| F-06 | [Storage health across the cluster](#f-06-storage-health-across-the-cluster) | Medium | Data sources checked on a real server; F-05 for long trends | OL-046 |

**Suggested order:**
1. **F-04.** It's small, it closes planned security hardening (OL-031), and F-01 and F-02 write to it.
2. **F-01.** It covers the biggest gap: today nobody learns that a server is down unless a page is open.
3. **F-05,** then **F-06.** F-06's pool forecast is better with F-05's longer history.
4. **F-03.** It needs evacuation proven.
5. **F-02.** It needs everything else, and a decision record of its own.

---

## F-01 Alerts when nobody is watching

**Status: brought forward and built on 2026-12-05, before 1.0** (D-030). What was built is described in [ALERTS.md](ALERTS.md); the plan below is kept as written. Differences from the plan: no periodic repeat while something stays wrong, and task results stay with the older `notifyTasks` setting. **2026-12-08 (D-061):** the start-up grace is a choice under Notifications, off by default; a daily repeat for a long outage stays out.

**What it does.** A server sends a MOS notification when:
- a paired server stops answering, or comes back;
- one of its own readings crosses a limit the administrator set (for example pool over 90 % full, CPU temperature over a limit for 5 minutes, memory nearly exhausted for 10 minutes, the selected pool missing);
- a move, evacuation or recovery finishes or fails. Task notices already exist.

MOS passes the notification on through whatever providers the administrator has configured there.

**Why.** The cluster dashboard only helps while someone has it open. The decisions above say that awareness (D-024 layer 1) means a missing server is noticed, and today it isn't unless someone looks. Unraid Connect shows online and offline status for every server, but only in its web dashboard. A push notice is the next step.

**Design sketch.**
- **Local checks need no network.** Each server checks its own readings against its own limits from the existing sampler (`agent/internal/metrics`). Limits are per server, kept in settings, and off by default.
- **Peer liveness needs a light background check.** This is an exception to D-021, which currently has no background polling between servers. Proposal: every 60 seconds, ask each paired server for `/v1/node` (or a smaller `/v1/ping`). A server is called offline after 3 missed answers in a row, and back online after 2 good ones. On a 3-server cluster that is a few small requests a minute. Record the exception in a new decision.
- **No duplicate notices.** With N servers, every survivor sees the same server go missing. Options:
  - **(a)** every server notifies, which is simple but noisy;
  - **(b)** only the surviving server with the lowest node ID among those that can still reach each other sends it. This is a tie-break, not a controller: if that server is gone too, the next one takes over;
  - **(c)** the administrator chooses which servers send cluster notices.

  Recommended: (b), with (c) as an override.
- **Hysteresis and cool-down.** A limit must stay crossed for its time window, and the same alert repeats at most once an hour. A recovery notice closes it.
- **Delivery.** Through the existing `mos.NotifyMessage` (MOS's local notification socket, best effort, one-second timeout). Each alert is also written to the F-04 timeline, so a lost notice still leaves a record.
- **Page.** A "Notifications" section under **Manage**: limits, which servers send cluster notices, and a **Send test notification** button.

**Decisions needed.** The D-021 exception (background liveness checks). The duplicate-notice rule. Whether alerting is on by default once paired.

**Risks.** Delivery depends on MOS's notification service, which was not observed working in the lab (OL-025). Too many notices teach people to ignore them, so the defaults should be few and high-value.

**Tests.**
- **Locally:** limit and window logic with fake samples; the offline and online state machine with fake peers; duplicate suppression with 3 to 5 fake servers; cool-down.
- **On real servers:** a notice arrives through a configured MOS provider; powering a server off produces exactly one notice; powering it back on produces exactly one recovery notice.

**Related:** OL-025 (notification socket), OL-031 (audit), D-021, D-024.

---

## F-02 Standby copies and "Recover here"

**2026-12-08 (D-072): not built.** After a power cut, Docker's own restart policies start containers before any start gate of this plugin can ask the holder; see the [design note](proposals/F-02-standby-design-note.md). The design below stays as the record of what was planned.

**What it does.**
- **Standby copies.** For workloads the administrator picks, a server sends a compressed copy on a schedule to a chosen second server (for example nightly, or every 6 hours). The copy is kept there, blocked from starting, and owns nothing. The page shows each copy's age and size.
- **Recover here.** If the original server is lost, an administrator on the server holding the copy chooses **Recover here**. The page says how old the copy is (that is how much data will be lost), shows when the original was last seen, and requires a typed confirmation that the original server is powered off or disconnected. Only then does the copy become the running workload.

**Why.** This is D-024's layer 2 ("operator-approved recovery") made usable. Today a move needs the source server to be running, so a dead server's workloads are stuck until it comes back. Proxmox offers the same pattern as scheduled storage replication: its documentation is clear that a failover loses whatever was written since the last copy, and that is the accepted cost here too.

**Design sketch.**
- **Reuse what exists.** The archive format (zstd, numeric owners, ACLs, xattrs, SHA-256-bound manifest), the authenticated range transfer (`agent/internal/artifact`), staged import, the LXC pre-start hook and Compose permission-file gate, and the destination profile from the move protocol (`ARCHITECTURE.md`).
- **A standby is not a move.** The source keeps running and keeps its authority epoch. The copy is imported fenced, with no epoch granted, and is marked as a standby in the destination's ledger.
- **Consistency.** First version: a short stop on the source for each copy (cold copy, the same guarantees as a move), with a schedule window the administrator chooses. Later: a filesystem snapshot without stopping, where the pool supports it (btrfs or ZFS; MOS's pool types still need checking). That is the same work as the roadmap's "faster incremental moves on btrfs or ZFS".
- **Retention and space.** Keep the newest N copies (default 1). The capacity check counts copies, staging and extraction, as it does for moves.
- **Recovery and the returning server: the central problem.** Without hardware fencing (D-024 §3b), the lost server might come back still believing it owns the workload. Proposal for a decision record:
  1. Every workload with a standby keeps a permanent start gate on its source, and not only while fenced. At boot, that gate allows a start only after the agent has asked the copy holder(s) whether a recovery happened, or after the administrator overrides it locally.
  2. **Recover here** writes a durable takeover record with the next epoch. A returning source learns of it through the gate check and stays fenced as a retained copy, exactly as after a move.
  3. The cost: a source that can't reach the copy holder at boot doesn't autostart that workload until an administrator says so. The page and a notice (F-01) explain why.
- **Gate on the release rule.** No standby release ships until lab tests show the returning-server case never produces two running copies. This includes power loss, network loss and a disk restored from backup.

**Decisions needed.** The permanent start gate and its boot behaviour. Whether a cold copy (short stop) is acceptable as the first version. Default schedule and retention. Whether copies can go to more than one server.

**Risks.** This is the plan most able to break the project's main rule. The start gate has to survive every MOS boot path, including MOS autostart and Docker restart policies, which the 1.0 lab work is still proving for moves. Copies use pool space and LAN bandwidth on a schedule.

**Tests.**
- **Locally:** ledger and gate state models, including fuzzing of takeover records against epochs; schedule and retention; capacity accounting.
- **On real servers:** a standby copy round-trip; **Recover here** with the source powered off; the source then booting with and without network to the copy holder; a disk restored from an older backup; Compose and LXC each.

**Related:** D-024 (layers 2 and 3, fencing, voters), `ARCHITECTURE.md` (cold migration), roadmap "faster incremental moves".

---

## F-03 Version and update coordinator

**Status: phase 1 (versions at a glance) brought forward and built on 2026-12-06, before 1.0** (D-033). What was built is in [CLUSTER-DASHBOARD.md](CLUSTER-DASHBOARD.md) ("Versions"). Phases 2 and 3 (guided rolling update, evacuation) are still planned; the plan below is kept as written.

**What it does.**
- **Versions at a glance.** One table shows each server's MOS version, plugin version and whether this plugin supports that MOS version. It warns when servers differ, or when a server is on a MOS version the plugin doesn't support yet.
- **Guided rolling update.** A checklist steps through servers one at a time:
  1. evacuate this server (optional, using existing evacuation);
  2. update the plugin, or MOS, on it;
  3. wait until it is back, healthy and paired;
  4. move its workloads back (optional);
  5. go to the next server.

**Why.** OL-038 showed the risk. A MOS system update moved all test servers to a version this plugin then refused, and the agent stopped until 0.9.14 shipped. A view that says "this plugin doesn't support MOS 0.6.x yet, don't update MOS on these servers" would have warned first. Mixed plugin versions are handled (an older peer shows fewer metrics), but nothing shows the operator the mix. Portainer manages updates and rollbacks of its agents across all environments from one screen. Proxmox users put a node into maintenance before updating it.

**Design sketch.**
- **Phase 1: read-only.** Every server already reports its MOS and plugin versions (`/v1/node`, `/v1/metrics` hardware facts). Add the supported-MOS list to that answer so mixed versions can judge each other. The page shows the table and the warnings. No new rights.
- **Phase 2: guided sequence.** The page drives the checklist with existing actions (evacuate, move back) and links to each server's own MOS plugin page for the update itself. The administrator updates each server in its own MOS WebUI. This keeps the rule that no server holds another's MOS administrator token (`DESIGN.md`).
- **Phase 3 (needs a decision): remote self-update.** A paired server asks another to update itself to a version the maintainer has released. That needs either the agent fetching a release from GitHub (an outward connection, against the current rule) or the asking server serving the verified `.deb` over the paired link. It also needs the sealed administrator session on the receiving side. Not proposed for the first version.
- **Optional release check.** "A newer MOS or plugin is out" needs internet access. If ever added, it is off by default, done by the page in the browser rather than the agent, and named in the security overview.

**Decisions needed.** Whether phase 3 is wanted at all. Whether any release check is acceptable.

**Built 2026-12-08 (D-070):** phases 2 and 3. The checklist is on the Cluster view and kept in the browser; the target is this server's own version (no release check on the internet); the update is item 9's remote action, which MOS's own plugin update carries out (D-069), or MOS on that server.

**Risks.** A rolling update that evacuates is only as safe as evacuation, which isn't yet proven on real servers (lab step 7).

**Tests.**
- **Locally:** the version table and support logic with mixed fake peers; checklist state.
- **On real servers:** a rolling plugin update across three servers with one workload moved off and back.

**Related:** OL-038, OL-028 (no downgrade below 0.9.9 while paired), roadmap "newer MOS releases".

---

## F-04 Cluster activity timeline and audit

> **The rest built on 2026-12-08 (D-060):** console link changes are recorded and the timeline is in the downloaded report.
>
> **Built on 2026-12-05, brought forward before 1.0 by the maintainer.** What was decided while building is in D-027; what is left is in OL-044. The text below is the original plan.

**What it does.** One timeline, on any server, of what happened across the cluster:
- tasks (start, stop, move, evacuation, recovery) from every server;
- security events: pairing approved (and which key fingerprint), link removed, pairing locked or unlocked, workload controls enabled or disabled, a move profile approved;
- F-01 alerts, once built.

It can be filtered by server, workload, kind and time, and exported with the cluster report.

**Why.** "What happened to this container last night?" can be answered today only server by server. A record of who approved which pairing, and when, is already planned hardening (OL-031, `SECURITY.md` "What is not done yet", item 3).

**Design sketch.**
- **Each server keeps its own record.** Tasks are already in SQLite on the pool (`agent/internal/tasks/store.go`). Add an `audit` table next to them: time, kind, actor (the MOS user name from the sealed session, or `peer:<node id>`), subject (node ID, workload UUID or fingerprint) and a short fixed-vocabulary detail. Bounded: keep 90 days or 10,000 rows, whichever is smaller. Without a pool, it is kept in memory and marked as such.
- **New route for paired servers only:** `GET /v1/activity?since=<cursor>`. It returns task and audit entries after a cursor (time plus sequence, with the agent's run ID as in D-023), capped in count and size, from a reviewed field list. No addresses or paths. Requests are made only while a page asks, like metrics.
- **The page merges.** It merges by time and marks entries from servers that didn't answer as missing, never as "nothing happened".
- **Console:** `nodecontrol-ctl activity [--node ID] [--since TIME]`.

**Decisions needed.** Whether MOS user names may travel to paired servers (they are LAN-only and paired-only, but they are personal data). The alternative is to send only "administrator on server X". Also the retention limits.

**Risks.** Small. A compromised paired server could send false history about itself. The page can only show what each server says about itself, so it labels every entry with its source server.

**Tests.**
- **Locally:** audit writes for every security action; bounds and pruning; cursor and epoch handling; field-list scan (as for metrics); merge order with a missing server.
- **On real servers:** a pairing and a removal appear on all three timelines.

**Related:** OL-031, `SECURITY.md`, D-021 (on-demand fetch pattern), D-023 (epoch cursor).

---

## F-05 Saved history and metrics export

**Status: brought forward and built on 2026-12-05, before 1.0** (D-031), except the optional HTTP endpoint, which is not built (D-062: a new port for numbers the export file already gives). **2026-12-08:** the export interval is a setting (`metricsExportSeconds`). What was built is in [CLUSTER-DASHBOARD.md](CLUSTER-DASHBOARD.md); the plan below is kept as written. Differences from the plan: the file is about 360 KB, not 1 to 2 MB; there is no "write only when the pool is awake" option because that cannot be detected reliably.

**What it does.**
- **Saved history.** Chart history survives a plugin restart or reboot, and can reach further back (for example 7 days at 5-minute points and 90 days at 1-hour points). It is stored on the selected pool.
- **Export.** Numbers can be fed into monitoring the administrator already runs (Prometheus or Grafana, Home Assistant and similar).

**Why.** History is lost at every restart today (OL-036), and 24 hours is too short to spot trends such as a pool filling slowly (useful to F-06). Homelabs that already run Grafana want one place for everything. Both are already listed as roadmap ideas.

**Design sketch.**
- **Persistence.** Two more rings (5 minutes and 1 hour), filled from the existing 1-minute ring. Every 10 minutes, all rings go to one file per server on the pool, written to a temporary file and renamed, roughly 1 to 2 MB. They are loaded at start, and a damaged file is discarded with a warning. Never on the boot disk. With no pool, behaviour stays as today.
- **The history route** (`/v1/metrics`) gains the longer resolutions. The page offers 7-day and 90-day ranges when a server has them.
- **Export without a new port (recommended first).** The agent writes a Prometheus text-format file to a path on the pool that the administrator chooses, for node_exporter's textfile collector or any tool that reads files. No listener and no outward connection. Off by default.
- **Export with a port (optional, later).** A read-only `/metrics` endpoint, off by default, bound to the cluster address only, with a decision on authentication. It is a new port on the server, so it needs its own decision and a line in the security overview.
- **Content.** The same reviewed field list as `/v1/metrics`. Exporting cluster-wide numbers from one server is possible, but each server exporting its own is simpler and needs no background polling.

**Decisions needed.** Retention lengths. Whether an HTTP endpoint is ever wanted.

**Risks.** Writes to the pool every 10 minutes keep disks from sleeping. The interval should be configurable, with a "write only when the pool is already awake" option where that can be detected.

**Tests.**
- **Locally:** downsampling correctness; save, load and a damaged file; text-format output against the Prometheus format specification; no writes when there is no pool.
- **On real servers:** history survives a reboot; disk spin-down behaviour with the default interval.

**Related:** OL-036, D-021, D-023, roadmap "metrics history that survives a restart" and "export to an outside monitoring system".

---

## F-06 Storage health across the cluster

> **Built on 2026-12-08 (D-063)** as a **Storage health** card on the Cluster view, from MOS's own smartd and SnapRAID files (choice (a), read as files, no credential), with a pool-usage record on the pool for the forecast and two optional notices. Unsynced-change counts are left out: they need `snapraid diff`, which spins up every disk. The plan below is kept as written.

**What it does.** A **Storage** view across all servers:
- each disk's health (SMART overall result, reallocated and pending sectors, temperature, power-on hours);
- each pool's parity state on SnapRAID pools (last sync, last scrub, unsynced changes);
- a forecast of when each pool will be full at its recent rate.

Problems can raise F-01 alerts: a failing disk, parity not synced for N days, a pool due to fill within N days.

**Why.** Storage is the main job of a NAS. MOS is built around mergerfs pools with SnapRAID parity, so "parity on server B hasn't been synced for 9 days" or "this disk has new pending sectors" are the warnings that matter most to MOS users, and today nobody sees them across servers. The roadmap already lists SMART and disk temperatures.

**Design sketch.**
- **Find out first what MOS already knows.** The MOS API has its own SMART service (`src/services/smart.service.js` in mos-api), and MOS has a SnapRAID component (`mos-snapraid` in mos-rootfs). Before building, check on a real server where these keep their results and in what form.
- **Data sources: a choice to make.**
  - **(a) Read MOS's own results.** Least duplicated work, but couples the plugin to MOS's internal formats and may need a credential, which D-021 avoided.
  - **(b) Read the kernel directly where possible.** Disk temperature via `/sys/class/hwmon` `drivetemp`, where present.
  - **(c) Run `smartctl` ourselves.** A new external command, against D-021's "no external commands" for the sampler. It would need to run rarely (every 30 to 60 minutes), outside the 10-second sampler, and must never wake a sleeping disk (`-n standby`).

  SnapRAID state likely comes from MOS's own status output or files. Unknown until checked.
- **Rate.** Disk health changes slowly: read every 30 to 60 minutes. Parity state hourly. Forecast from F-05's longer history (before F-05, from 24 hours, labelled low-confidence).
- **Privacy.** Disk name, model, size, health flags and counters only. Never serial numbers (the security overview already promises this). Pool names, as today.
- **Route.** Extend `/v1/metrics` hardware facts, or add a small `/v1/storage`, enrolled only, with a reviewed field list.

**Decisions needed.** The data source (a, b or c). Whether a new external command is acceptable in a separate, slow collector.

**Risks.** Waking sleeping disks (must be avoided by design). Formats that differ between MOS versions if (a) is chosen.

**Tests.**
- **Locally:** parsers against captured, cleaned sample outputs; the forecast maths; no serial numbers in output (scan, as for metrics).
- **On real servers:** where MOS keeps SMART and SnapRAID results; disks left asleep; the values agree with MOS's own disk page.

**Related:** OL-037 (metrics on real hardware), roadmap "SMART health, disk temperatures".

---

## Ideas on hold

Considered on 2026-12-05 and **not planned now**, by the maintainer's choice. They may come back later. Each keeps a short record so the reasoning isn't lost.

| ID | Idea | What it would do | Why it could help | Notes | Open loop |
|---|---|---|---|---|---|
| F-07 | Self-repairing membership | Paired servers pass on each other's address changes; removal can spread with consent; joining two existing groups in one step | A DHCP address change breaks a pairing in 0.9.14; following a paired server's own address change was built on 2026-12-05 (D-028); hints and removal suggestions on 2026-12-08 (D-066); one-step joining of two groups is not built | Already tracked as OL-026 and OL-027; D-024 counts it as layer 1 | OL-026, OL-027 |
| F-08 | Wake-on-LAN and power actions | Any server wakes a sleeping one; clean shutdown or restart of a peer after checking for running work and unfinished moves | The "wake the backup server, copy, shut it down" pattern is common on Unraid, whose community Wake-on-LAN plugin is marked deprecated | Fits well with F-02 scheduled copies. **Built 2026-12-08:** Wake-on-LAN (D-071); restart and shutdown are remote maintenance actions (D-069) | OL-047 |
| F-09 | Placement tags and rules | Labels on servers and workloads (`gpu`, `ssd`, "keep together", "never together") used by evacuation and the move destination picker | Evacuation picks sensible targets instead of only checking free space | Lesson from Proxmox: strict rules can silently block maintenance mode; a blocked move must always be reported. **Built 2026-12-08 (D-067):** server tags and workload needs/avoids; a blocked move or a workload left behind by an evacuation is always named with its reason; pair rules ("keep together", "never together") not built | OL-048 |
| F-10 | Per-workload usage and destination suggestions | CPU, memory and disk per container and stack; suggest which server has room | Makes the evacuation capacity check accurate | Roadmap idea "per-workload CPU and memory". **Built 2026-12-08 (D-068):** CPU and memory per container and project in the Node view, and a ranked destination suggestion in the move plan; disk use per workload and history not built | OL-049 |
| F-11 | Witness device | A small always-on machine as a vote-only peer, giving a two-server group a third vote | Needed only if automatic failover is ever built | Described in D-024 §5; not scheduled. **2026-12-08 (D-075):** [design note](proposals/F-11-witness-design-note.md), not built | OL-050 |
| F-12 | Deploy one stack to several servers | Push one Compose definition to chosen servers, like Portainer's Edge Stacks | One place to roll out the same service | Moves the project towards orchestration; each copy must be its own workload with its own owner. **Built 2026-12-08 (D-073):** off by default on each receiver; created through MOS's own Compose API; copies are not kept in step | OL-051 |

Not an idea from this list, but asked for on 2026-12-06 and built on 2026-12-08: the **cluster terminal** (OL-056, D-074), as nine named read-only commands, never free-form commands.

---

## Research (2026-12-05)

Public sources read to find what similar tools offer and what went wrong for them. Nothing was copied. The lessons are what shaped the plans above.

| Tool | What it does that's relevant | Lesson for NodeControl |
|---|---|---|
| **MOS** itself | A Devuan-based server OS with mergerfs pools, SnapRAID parity, Docker, LXC and VMs, a Go notification service with web push, and the MOS Hub for plugins | Storage health (F-06) and MOS notifications (F-01) use what MOS users already rely on. |
| **Proxmox Datacenter Manager** (1.0 to 1.2) | One view over several Proxmox clusters; start, stop and migrate across them; a map of running migrations; detects the same cluster added twice | Cross-cluster moves trip over storage and network names that differ, so users wrote their own checklists. Precondition checks are still on PDM's roadmap. NodeControl's move checks already go further and should stay strict. |
| **Proxmox storage replication** | Scheduled ZFS copies of a guest to another node; can be combined with HA | The model for F-02: scheduled copies, with data loss since the last copy accepted and stated. Replication works only with matching storage set up on both sides. |
| **Proxmox HA affinity rules and maintenance mode** | Rules for where guests may run; maintenance moves guests off a node; automatic rebalancing added in 9.1.8 | Strict rules can silently block maintenance. Kept for F-09 if it returns, and for F-03's evacuate step: always say why something can't move. |
| **Unraid Connect** | Cloud dashboard of every server's health, storage, network and containers, with online and offline status | A status dashboard is expected. Notifications (F-01) are the step beyond it. NodeControl stays LAN-only with no cloud account. |
| **Portainer** | One server managing many Docker environments; groups and tags; agent updates and rollbacks from the UI; Edge Stacks deployed to groups | Supports F-03 (see and update versions across servers) and F-12 (built 2026-12-08, D-073). Portainer has a central server; NodeControl doesn't (D-024). |
| **Unraid community plugins** | A deprecated Wake-on-LAN plugin still used for nightly backups; rsync backup scheduling; a plugin that copies containers to a second server | Shows demand for F-08 and F-02. Users currently put these together from scripts. |

### Sources

- [Help Net Security: MOS overview](https://www.helpnetsecurity.com/2026/02/16/mos-open-source-modular-os-servers-homelabs/)
- [Linuxiac: MOS for homelabs](https://linuxiac.com/mos-is-a-new-open-source-server-os-aimed-at-homelabs-and-self-hosting/)
- [MOS documentation (staging)](https://j000k3r.github.io/mos-docs-staging/docs/intro)
- [Proxmox Datacenter Manager 1.2 press release](https://proxmox.com/en/about/company-details/press-releases/proxmox-datacenter-manager-1-2)
- [Proxmox Datacenter Manager roadmap](https://pdm.proxmox.com/docs/roadmap.html)
- [Proxmox forum: checklist for moves between clusters](https://forum.proxmox.com/posts/858611/)
- [Proxmox VE storage replication](https://pve.proxmox.com/wiki/Storage_Replication)
- [Proxmox forum: affinity rules blocking maintenance reboots](https://forum.proxmox.com/threads/affinity-rules-are-able-to-block-maintenance-reboots.184915/)
- [Proxmox VE 9.1.8 automatic rebalancing](https://www.virtualizationhowto.com/2026/04/proxmox-9-1-8-finally-rebalances-ha-workloads-automatically/)
- [Unraid Connect overview](https://docs.unraid.net/unraid-connect/overview-and-setup)
- [Portainer environments](https://docs.portainer.io/admin/environments)
- [Unraid forum: Wake-on-LAN plugin deprecated](https://forums.unraid.net/topic/174619-wake-on-lan-plugin-deprecated-possible-workaround)
- [Unraid forum: wake, back up, then shut down a backup server](https://forums.unraid.net/topic/102529-cron-script-to-power-up-wol-and-shutdown-the-backup-unraid-server/)
- [Unraid Rsync plugin](https://ca.unraid.net/apps/unraid-rsync-1q5v71x1vub5v5)

Some of these are forum posts and third-party articles rather than official documentation. They were used for what users ran into, not as specifications.

## How to start one of these

1. Check that 1.0 is out, or that the maintainer has explicitly decided otherwise.
2. Write a decision record in `DECISIONS.md` that settles the plan's "Decisions needed".
3. Write a build handoff with the files to change, the tests to write first and what "done" means, following earlier handoffs.
4. Update the plan's open loop in `OPEN-LOOPS.md` and this document when work starts and when it ends.
