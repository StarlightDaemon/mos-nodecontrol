# Cluster dashboard

What 0.9.12 adds, as built: live numbers and short history for every paired server, on the plugin page and as a card on MOS's own Dashboard. Decisions and their reasons are in [DECISIONS.md](../DECISIONS.md) D-020 to D-023. Nothing here has run on a real MOS server yet; see [TESTING.md](TESTING.md).

## What the operator sees

| Where | What |
|---|---|
| MOS **Dashboard** | A card titled **MOS NodeControl**: "3 of 4 servers online", one line per server with a state dot and CPU and memory bars (up to 8, then "+N more"), and the link **Open MOS NodeControl**. A server that answers but runs a version before 0.9.12 is marked "Online · update needed". Before setup it says **Finish setup in MOS NodeControl.** |
| Plugin page, **Cluster** | A summary strip (servers online, CPU threads, cluster CPU, memory, pool space, network), one chart with a line per server (CPU, memory or network; 1 hour or 24 hours), and a card per server. Choosing a card opens that server in the Server view. |
| Plugin page, **Server** | One server: system facts, processor with per-core bars, CPU and load history, memory, network, disks, pools and its workloads. |
| Plugin page, **Manage** | Everything the page had before 0.9.12: setup, pairing, paired nodes, workloads, node controls and tasks, plus notifications. One section at a time, chosen with sub-tabs (see "Manage sections" below). |

The page opens on **Cluster** once the server has its identity and on **Manage** while setup is unfinished. The chosen view, time range and server are remembered in the browser (`localStorage` keys `nodecontrol.view`, `nodecontrol.range`, `nodecontrol.node`). The page does not touch MOS's address bar or router.

**Why there is no "NodeControl" entry in the MOS sidebar:** the sidebar is a fixed list in the MOS frontend with no hook for plugins ([platform notes](mos-platform-notes.md)). The plugin never modifies the host page, so the Dashboard card and **Plugins → MOS NodeControl** are the two ways in. A real entry needs a change in MOS itself (OL-033).

## Where the numbers come from

Each agent samples its own server from `/proc` and `/sys` (package `agent/internal/metrics`). It runs no commands and calls no MOS API for this.

| Number | Source | Notes |
|---|---|---|
| CPU busy %, per core | `/proc/stat` | Difference between two samples; idle and iowait count as not busy. Steal time (a virtual machine waiting for its host) counts as busy and is also reported on its own as `cpu_steal`, current value only, left out when zero (D-025). The Node view shows it as **Taken by the host (steal)** when it is above zero. |
| Load 1, 5, 15 min | `/proc/loadavg` | |
| Memory | `/proc/meminfo` | Used = total − available. Cache = `Cached` + `Buffers` + `SReclaimable`. Swap used = total − free. |
| Network in / out | `/proc/net/dev` | Bytes per second. "Primary" is the interface that holds the cluster address; "all" sums physical interfaces (those with a `/sys/class/net/<name>/device` link), so bridges, veth pairs and container interfaces are not counted twice. |
| CPU temperature | `/sys/class/hwmon`, `/sys/class/thermal` | `k10temp` (Tdie, else Tctl), `zenpower`, `coretemp` package sensor, else the `x86_pkg_temp` thermal zone. No sensor → no value; the page shows a dash. |
| Pools | mount table + `statfs` | Filesystems mounted exactly one level under `/mnt/`, plus the selected pool. tmpfs, overlay and network filesystems are skipped. Name, size, free space and the part of the free space only root may use (the filesystem's reserve). |
| Disks | `/sys/block` | Name, size, kind (NVMe, SSD or hard disk) and model. Loop, RAM, device-mapper, md, nbd, optical and floppy devices are skipped. No serial numbers. |
| System | `/proc/sys/kernel/osrelease`, `/proc/cpuinfo`, `/proc/uptime` | Kernel, architecture, CPU model, sockets, cores, threads, boot time. |

**Schedule.** One sample every 10 seconds (the first after 1 second). Disks, pools, interfaces and sensors are looked up again once a minute, so a pool mounted later appears within a minute. For the first five minutes after the agent starts, while it finds no pool or its own pool is not mounted yet, it looks for pools at every sample instead and marks its answer `pools_pending`: after a boot MOS mounts the pools a little later than it starts plugins. The page then shows **not read yet** for that server, and the cluster's pool total says how many servers it leaves out. A server that really has no pool says so after those five minutes.

**Pool percentage (D-038).** Space in use out of the space that can be used: `(size − free) / (size − reserve)`, which is what `df` prints and what MOS shows. Up to 0.9.15 the reserve was counted as used. A server that does not send `reserved_bytes` (0.9.15 or earlier) is shown with the old figure.

**History.** Four rings per server: 360 points at 10 seconds (1 hour), 1440 points at 1 minute (24 hours; each is the average of six samples, plus the highest CPU sample as `cpu_max`), 2016 points at 5 minutes (7 days) and 2160 points at 1 hour (90 days). The two longer rings are filled from the one-minute ring the same way. The page says since when each server has history.

**Versions (D-033).** At the bottom of the Cluster view, a table lists every server, this one and any that is not answering (with its last known values, marked "not answering"): its MOS version, its MOS NodeControl version, and whether its own MOS NodeControl lists that MOS version as supported (Yes, No, or "Not reported (older MOS NodeControl)" for a server on 0.9.14, which sends no list; nothing is guessed for it). Above the table, notes appear only when true: servers run different versions of MOS NodeControl; a server's MOS version is not in its own list, so its agent will not start after a restart until MOS NodeControl is updated on it; servers run different MOS versions. Under it, a reminder to check support before updating MOS, with the versions each reporting MOS NodeControl supports. It is read-only and needs no internet, so it cannot know a MOS release that no installed plugin lists. Each server sends its list as `supported_mos` in its `/v1/metrics` answer, also shown by `nodecontrol-ctl metrics local` and `cluster`.

**Saved history (D-031).** The 1-minute, 5-minute and hourly rings are saved to `metrics-history.bin` in the agent's state folder on the selected pool: every 10 minutes and once more when the agent stops, through a temporary file that is then renamed. At start the file is read back, so charts continue after a restart or reboot with a gap for the time the server was off. The 10-second ring is not saved.

- Nothing is ever written to the boot disk. Saving happens only when the state folder is on a pool and that pool is mounted; a server without a pool keeps history in memory only, as before.
- A file that is damaged (cut short, changed, not this format) is removed with a warning in the log, and history starts from now. Points older than their ring holds, or dated after the current time, are left out.
- The file is at most 360 KB. A full save took 2 ms on the development machine.
- **Saving keeps the pool's disks awake.** If your disks should spin down, save less often or not at all:

| Key in the plugin's `settings.json` | Default | Meaning |
|---|---|---|
| `saveHistory` | `true` | `false`: history in memory only. |
| `historySaveMinutes` | `10` | Minutes between two saves, 1 to 1440. With 60, a power cut loses up to an hour of the 24-hour chart. |
| `metricsExportFile` | none | See below. |

Every key of the settings file is listed in [SETTINGS.md](SETTINGS.md).

Settings are read when the agent starts.

**Export file (D-031, off by default).** For monitoring you already run. Set `metricsExportFile` to a full path that ends in `.prom`, in a folder on a pool, for example:

```json
{ "metricsExportFile": "/mnt/tank/monitoring/nodecontrol.prom" }
```

Once a minute the agent writes this server's own current readings to that file in the Prometheus text format: CPU (total, per core, steal), load, memory, swap, network rates, CPU temperature, pool sizes and free space, uptime, and the plugin and MOS versions. Every name starts with `mos_nodecontrol_`. node_exporter's textfile collector, or any tool that reads such files, can pick it up. There is no network port and no connection to anything; other servers' numbers are not in the file (each server writes its own).

- The folder must already exist, belong to root and be writable only by root, and no part of the path may be a link. Otherwise nothing is written and the agent's log says why. The file itself is readable by everyone.
- It is written only while that pool is mounted, and through a temporary file, so a reader never sees half a file.
- A write a minute keeps that pool's disks awake. To write less often, set `metricsExportSeconds` (15 to 3600, default 60; D-062), for example `"metricsExportSeconds": 900` for every 15 minutes.
- There is no HTTP `/metrics` endpoint and none is planned: it would be a new listening port on the server for numbers this file already gives node_exporter (D-062).
- The file holds no addresses, interface names or paths. Pool names are in it.

**Cost, measured** (development machine, Intel i7-8650U, Go 1.24.4): one sample takes 54 µs and allocates nothing (the files stay open and are re-read in place); the once-a-minute refresh takes 145 µs. A 10-minute run used 17.65 ms of CPU time, 0.0029 % of one core, and the process grew by 540 kB. Targets were under 0.1 % and under 2 MB. Reproduce with `go test -bench . ./internal/metrics` and `NC_SOAK=10m go test -run TestSoak -timeout 15m ./internal/metrics`.

## How the numbers travel

```text
browser page ──MOS plugin query──▶ nodecontrol-ctl metrics … ──Unix socket──▶ local agent
                                                                                 │ only when asked
                                                                                 ▼
                                                    GET /v1/metrics over the existing pinned
                                                    mutual-TLS link, to enrolled peers only
```

- **No new port and nothing new in the open.** `/v1/metrics` is one more route on the existing peer listener and, like `/v1/node`, answers only a certificate that is enrolled now. Anything else gets `403`.
- **Fetched only when someone looks.** The agent asks its peers only while a page or the Dashboard card is asking it. An idle cluster exchanges nothing extra.
- **Read-only.** The route takes `GET` only and changes nothing.

### Peer route

`GET /v1/metrics?res=fine|coarse&since=<sequence>&epoch=<run id>&static=1`

- `res` (default `fine`) selects the ring. `since` and `epoch` ask for only the points after a known one; if the epoch is not this run's, or the sequence is no longer held, the whole ring is sent with `"full": true`. `static=1` adds the hardware facts (asked for on first contact and every 10 minutes).
- `400` for a malformed parameter, `503` before the node has an identity, `404` on a peer older than 0.9.12.

```json
{
  "node_id": "…", "hostname": "nas-a", "status": "ok",
  "plugin_version": "0.9.12", "mos_version": "0.6.3-stable",
  "epoch": "…", "history_since": 1796500000,
  "static": { "kernel": "…", "arch": "amd64", "cpu_model": "…", "sockets": 1, "cores": 4, "threads": 8,
              "memory_total_bytes": 0, "swap_total_bytes": 0, "boot_time": 0,
              "disks": [{ "name": "sda", "size_bytes": 0, "kind": "hdd", "model": "…" }] },
  "current": { "t": 0, "uptime_seconds": 0, "cpu": 38.2, "per_core": [0], "load": [0.5, 0.4, 0.3],
               "memory_total_bytes": 0, "memory_used_bytes": 0, "memory_cached_bytes": 0, "memory_available_bytes": 0,
               "swap_total_bytes": 0, "swap_used_bytes": 0,
               "rx_primary": 0, "tx_primary": 0, "rx_all": 0, "tx_all": 0, "temp_c": 45,
               "pools": [{ "name": "tank", "total_bytes": 0, "available_bytes": 0, "reserved_bytes": 0 }] },
  "series": { "res": "fine", "step": 10, "first_seq": 1200, "full": false,
              "t": [1796500000], "cols": { "cpu": [38.2], "temp": [null] } }
}
```

History is sent as columns: one `t` array and one array per metric (`cpu`, `load1`, `load5`, `load15`, `mem_used`, `mem_cached`, `mem_avail`, `swap_used` in MiB, `rx`, `tx`, `rx_all`, `tx_all` in bytes per second, `temp`; the coarse ring adds `cpu_max`). A missing reading is `null`. A full 24-hour answer is about 150 kB.

**What every paired server can see about this one:** host name, MOS and plugin versions, kernel and CPU model, core counts, memory and swap totals and use, load, CPU temperature, network throughput (rates only), disk names, sizes, kinds and models, and pool names, sizes and free space. **Not sent:** IP or MAC addresses, interface names, mount paths, disk serial numbers, process lists, file names, or anything from inside a workload. A test scans the answer for these.

### What the local agent does with peers

- Each peer has one cache entry. A peer asked less than 2 seconds ago is not asked again; a peer is never asked twice at once.
- All peers are asked in parallel with a 3-second limit. A peer that does not answer is shown with what it last sent and **last seen**, and is not retried for 15 seconds.
- A peer that answers `404` runs an older version. The agent falls back to that peer's `/v1/node` answer (memory, load and the selected pool) and the page says **Update MOS NodeControl on this server for full metrics.** It is checked again once a minute, so the note clears by itself after the update.
- Everything a peer sends is checked before it is kept or shown: sizes are capped (4 MB answer, 1024 cores, 64 disks, 32 pools, ring lengths), text is cut to printable characters, numbers are clamped to possible ranges, and the node ID must be the pinned peer's.
- A removed peer's cache entry is dropped.

### Command the page runs

`nodecontrol-ctl metrics …`, through the MOS plugin query API. Read-only; needs no session, like `status` and `peers`.

| Command | Returns |
|---|---|
| `metrics local [--res fine\|coarse]` | This server only. Never contacts a peer. |
| `metrics cluster [--current] [--res fine\|coarse] [--since CURSOR]` | This server and every paired one. `--current` leaves the history out (the Dashboard card uses this). |
| `metrics node ID [--res …] [--since CURSOR]` | One server by node ID. |

The answer has `observed_at`, `ready` (false before setup), `res`, `cursor` and `nodes`. Each node carries the fields above plus `local`, `reachable`, `last_seen` and, for an older peer, `legacy` with `resources` and `pool`. `cursor` is an opaque token the page sends back with `--since` to get only new points; it holds a run ID and sequence number per server and nothing else, and contains only characters the MOS query API allows. A cluster answer completes within 5 seconds.

## The page

- **Polling.** One request every 5 seconds while the page is visible (the card: every 15). Hidden tab: no requests. After three failures in a row: every 30 seconds until one succeeds. Never more than one request in flight. The 24-hour ring is asked at most once a minute.
- **Charts** are plain SVG drawn by `page/src/LineChart.vue`; no chart library is bundled. Gaps (a server that was off) stay gaps. With a mouse, hovering shows the time and each server's value by name; on a phone a tap shows them and keeps them until a second tap on the chart or a tap anywhere else. Charts stretch with the width of their box.
- **Colours.** Eight fixed colours chosen to stay apart for the common forms of colour blindness; a ninth server reuses the first colour with a dashed line. A server keeps its colour while the page is open. Colour is never the only cue: names are in the legend, the tooltip and on every card.
- **Theme.** All surfaces, text and state colours come from the Vuetify theme variables of the host, so the page follows MOS's light and dark themes.
- **Units.** Percent, GiB/TiB for memory and pools, MB/s for network (decimal), °C.

## Layout

Since 2026-12-06 (D-034) the page and the Dashboard card are laid out for a phone first and widen when there is room.

- **Sized by the plugin's own space, not the window.** MOS puts the page inside its own WebUI (with its menu and margins) and the card in a Dashboard column, so the browser window says little about the room the plugin gets. Every view therefore uses CSS container queries on its own root (`container-type: inline-size`), and each wide table is its own container, so a table in a half-width card decides by its own width. There are no viewport media queries left except `prefers-reduced-motion`. Every rule is scoped to the plugin; nothing styles MOS's page.
- **Breakpoints** (widths of the plugin's own box, 1rem = 16 px):

  | Width | What changes |
  |---|---|
  | below 17.5rem | The four view tabs become two rows of two. |
  | below 20rem (a card) | Server view facts show the name above the value. |
  | below 22rem (a chart) | The time axis keeps its first, middle and last label. |
  | below 36rem (a chart) | The tooltip sits at the chart's left edge instead of beside the cursor. |
  | 26rem | The Dashboard card shows each server on one line (below: name, then the two meters). |
  | 30rem | Tabs, metric and range switches become one row; pairing buttons stop stretching. |
  | 34rem | A table becomes a real table (below: each row is a small block of "label above value" pairs, two to a line). Linked servers, with eleven columns, waits until 50rem. |
  | 44rem | The Server view shows its cards in two columns. |

- **Phones.** Every button, switch, select and field is at least 44 px high; field text is 16 px, so phones do not zoom in when a field is touched. Vuetify's 28 and 36 px buttons are raised to 44 px inside the plugin and may wrap a long label. Pairing codes are shown large, in the groups the agent sends (`482 913`, `305 118 7264`), each pairing request in its own box with Approve as a full-width button. Confirmations use the browser's own dialog, which phones show as a touch dialog. No figure is shown only on hover: the card writes out CPU and memory percentages and "offline" or "Online · update needed", and the Server view writes out the busiest and least busy thread.
- **Motion.** The plugin has no animations of its own. With "reduce motion" set on the device, transitions and animations inside the plugin (for example Vuetify's button ripple) are switched off.
- **Browser versions.** Container queries need Chrome or Edge 105, Safari 16.0 (iOS 16.0) or Firefox 110, or later (all released in 2022 and early 2023). On an older browser the `@container` rules are ignored and the plain rules apply, which are the phone layout: the page still works at any width, just narrower than it could be on a large screen (one column, tables as stacked rows). `min()` in the grid sizes needs Chrome 79, Safari 11.1 or Firefox 75.
- **Checked locally** by rendering every view from made-up data in headless Firefox at 320, 360, 390, 768 and 1280 px, light and dark, with stand-ins for MOS's Vuetify components (see `docs/TESTING.md`). How MOS's own WebUI frames the plugin on a phone has not been seen yet (OL-053).

## Storage health

Below Storage health, with two or more servers, **Rolling update** (D-070) is a checklist that brings every server to this server's MOS NodeControl version, one at a time: the current server's steps (optional evacuation, the update through item 9's action or MOS itself, waiting for it to answer with the new version and report healthy, optional move back) and **Next server**, closed until that server is back. The checklist lives in the browser's local storage (`nodecontrol.rolling`), never on a server.

Below the Versions card the Cluster view shows **Storage health** (D-063): one block per server with a table of disks (kernel name, model, temperature, sector counts, when MOS's disk monitor last read it) and a table of pools (SnapRAID last sync, scrub and check; when the pool will be full at its rate of the last two weeks). A line above the blocks counts disks that need attention and pools that may be full within 14 days. The page asks `nodecontrol-ctl storage cluster` when the view opens and every 5 minutes while it stays open; each server reads MOS's files every 30 minutes. Nothing wakes a disk and no serial number is shown.

## Limits and what is open

- Not run on MOS: whether the frontend in 0.6.3-stable shows plugin Dashboard cards at all (OL-034), and whether a non-admin MOS user is refused by the plugin query API, as MOS's source says (OL-035, D-064).
- History is saved to the pool since 2026-12-05 (D-031); a server without a pool still loses it on restart. Not yet seen surviving a reboot on a real server (OL-045).
- The charts' temperature covers the CPU only. Disk temperatures and sector counts are on the **Storage health** card, as MOS's disk monitor last recorded them, without history (D-063). Per-disk I/O, GPU and fan readings are not collected ([ROADMAP](ROADMAP.md)).
- Pool detection reads mounts, not MOS's pool list; an unusual layout could show a non-pool mount under `/mnt/` or miss a pool mounted elsewhere.

## Copying a page as text

**Copy this view**, at the top of every view, puts the view on the clipboard as plain text, to send instead of a screenshot.

- It starts with five lines: the title, the view (and the Manage section), the server, the MOS NodeControl and MOS versions, and the time. The rest is the view from top to bottom.
- A button is written in square brackets (`[Pair]`), the chosen tab or range as `[Cluster: selected]`, a button that cannot be pressed as `[Pair: not available]`. A table row is written as `name: value` pairs. A chart is written in words: the newest, lowest and highest value of each line. A tick box is `[x]` or `[ ]`.
- It holds only what the view shows at that moment. It is made from the page as drawn and reads nothing else: not the browser's storage, not the MOS session, not password fields, not sections that are hidden or folded shut. Key fingerprints are shortened to the form the tables use. Pairing codes are replaced with `[hidden]`. Server names, addresses and other visible details can still appear. Use the redacted support report when sharing diagnostics.
- Browsers allow a page to write to the clipboard only over HTTPS. Over plain HTTP the report appears in a text box under the button instead: select it and copy.
- Selecting part of the plugin's page and copying gives the same text form for the selected part. Select-all on the whole MOS page includes the plugin's button labels, which the host's button style left out before.

## Manage sections

Manage shows one section at a time: **Pairing**, **This server**, **Linked servers**, **Workloads**, **Moves**, **Notifications** and **Tasks**. They are chosen with a row of buttons in the style of the Server view's server choice (MOS's own second-level tabs were not available to copy the look from; the saved MOS frontend files show none).

- The chosen section is remembered in the browser (`localStorage` key `nodecontrol.manage`), like the view. The host's address and router are never used (D-020).
- A section is offered only while it has something to show (no **Linked servers** before the first link). If the remembered section is not there, the first one is shown, and the remembered one opens again when it returns.
- While setup is unfinished (no storage pool chosen, or no cluster address picked) a **Set up this server** card is shown above the views, with the step that is missing and its outcome. The page opens on **This server**, whatever was remembered.
- Every section stays loaded while another is shown; it is only hidden. Nothing a section is doing is interrupted by looking at another, and the page asks the agent exactly what it asked before.
- What waits is counted on its tab: pairing requests in either direction, moves to finish, tasks queued or running, warnings. A dot marks a section that holds an error message. Each count has words for screen readers.
- A pairing request from another server is also announced above the sections ("nas-b wants to pair with this server.") with a button that opens **Pairing**. The page never switches section by itself.
- The outcome of an action ("nas-a and nas-b both removed their link.", "Start lxc/web on nas-a: task recorded") is shown beside the action, in its own section: on the workload's row, under the move form, in **Moves**, in **Tasks**, in **Linked servers**. A refusal is shown in the same place, with the reason.
- **Pairing** lists only servers not yet linked. **Linked servers** is one table holding every linked server, with its status, address, versions, capacity, key fingerprint, link date, last contact and **Remove link**.
- **Node view → Workloads** shows each workload's CPU (in cores) and memory, read from the kernel's control groups every 10 seconds on that server; "—" means not read (the workload is stopped, or its group was not found), never zero. A project's containers are summed under the project (D-068).
- **Workloads** lists every server's workloads (type, name, status, server); actions and the move form act on the chosen source server. **Moves** holds moves to resume, completed moves with or without retained source data, move storage limits, and maintenance and evacuation.
