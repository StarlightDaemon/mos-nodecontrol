# Changelog

Versions are plain `X.Y.Z`.

## Unreleased

- **Failed tasks now reach e-mail and push notifications.** A failed task is sent to MOS with the priority `alert` instead of `high`, which MOS's notifier did not pass on to providers by default. An alert that starts (a server not answering, a pool filling up) is sent as `warning`, its end and everything else as `normal` ([ALERTS.md](docs/ALERTS.md)).
- **Moves wait their turn behind MOS's own backups.** Before an LXC container is checked, adopted, stopped for a move or started on the destination, the plugin asks MOS whether it is backing up, restoring, snapshotting or copying that container, both through MOS's container list and by looking for MOS's own command-line tool at work on it. If so, the step is refused with the operation named, and nothing is stopped or changed; try again when MOS has finished. LXC moves now need the MOS session for this, as Compose moves already did.
- **Uninstalling no longer strands LXC containers this server owns.** The start check that MOS NodeControl adds to an adopted or moved container now keeps working after the plugin is uninstalled, using a copy of its decision program kept in the plugin's folder on the pool: a container this server owns still starts, and one that was moved away still does not. Without that copy the check refuses with a plain reason instead of a bare "not found". `nodecontrold gates` lists the checks; [INSTALL.md](docs/INSTALL.md#uninstalling) says what stays after an uninstall. Start checks written by earlier versions are brought up to date when the agent starts.
- **A copy of a managed container no longer inherits its permission to start.** The start check now names its container, and LXC's own name for the container being started must match. A MOS backup restored under another name, a clone or a renamed container is refused with a message that says so, instead of starting on the original's authority.
- **An introduced server must confirm its own server ID before it is linked.** When a linked server introduces another one, this server now connects to the introduced server itself, over TLS pinned to the introduced key, and links it only if that server's certificate and signed announcement name the same server ID and address. It also refuses when that address belongs to a server already linked here, or when another server on the network announces that ID with a different key. Before, the server ID came from the introducer alone. An introduced server that is off is not linked until it can answer; the page says why, and the activity record has an "introduction refused" entry.
- **Documentation and tests: every identity field is tied to the key that sent it.** THREAT-MODEL has a new table of every place where a server ID, a fingerprint, an address or a move's source is taken from a request, how it is tied to the authenticating key and the pinned key, and which test proves it. New tests cover a signed command naming another server, a move or activation check naming another source, the archive asked for by a server that is not the destination, and a disconnect removing only the sender.
- **The network process is kept out of the pools where the kernel allows it (OL-063).** With Landlock in the kernel, the unprivileged network process can only write in its own folder in RAM and read a few system folders; the pools, container folders and the boot device are out of its reach even where MOS leaves them writable for every user. The health report's new `network_confinement` field says whether this is in force; without Landlock the process runs as before.
- **A renamed plugin folder no longer leads to fresh state (OL-062).** If `.mos-nodecontrol` on the pool that holds this server's state is renamed or moved away, the plugin refuses to start with empty state and says to put the folder back, naming the folder and the record on the boot device. Before, logs, tasks and transfers created a new, empty folder in its place, which stood in the way of putting the old one back.
- **The page names workloads and servers instead of showing their IDs (OL-065).** Task texts, move checks and activity lines show the workload's and the server's name, with the ID as hover text. "Accepting workloads" and "Workload controls locked" are now two lines, each saying what it means. The Workloads tables no longer repeat the server in a column, since each table is already for one server. Records and the console keep the IDs.
- **Containers that share a network are not split by a move.** A Compose project with a service that uses another container's network, or a project whose container is the network of a container that stays behind, is refused in the plan and the move check, with both containers named. Before, the first case had a general refusal and the second was not noticed.
- **Witness device (F-11) is not built.** A design note explains why: a witness only adds a vote, and votes matter only for automatic failover, which MOS NodeControl does not do (D-075, `docs/proposals/F-11-witness-design-note.md`).

- **Read-only commands on linked servers (cluster terminal).** Under **Manage → Linked servers**, run one of nine named read-only commands (status, versions, uptime, memory, pools, disks, workloads, tasks, log) on one linked server or all, each answer under its name. Each server must allow it; there is no free-form command (D-074).

- **Deploy one Compose project to several servers (F-12).** Under **Manage → Linked servers**, send a Compose definition to chosen servers; each must allow it under **Manage → This server** (off by default). Each copy is its own workload (D-073).

- **Standby copies (F-02) are not built**, and a design note explains why: after a power cut, Docker restarts containers before MOS NodeControl could check that no other server took the workload over (D-072, `docs/proposals/F-02-standby-design-note.md`).

- **Wake a linked server (F-08).** Under **Manage → Linked servers**, a server that has not answered for a minute can be woken with one Wake-on-LAN packet. The MAC address is learned from the server itself and kept on this server only (D-071).

- **Rolling update (F-03).** The Cluster view guides you through updating every server to the MOS NodeControl version this one runs, one server at a time, with optional evacuation and move back; the next server waits until the current one is back on the new version and healthy. The checklist is kept in your browser (D-070).

- **Maintenance of a linked server (OL-057).** From **Manage → Linked servers**, update MOS NodeControl on another server, restart it or shut it down, through that server's own MOS. Each action is off until an administrator on that server turns it on under **Manage → This server**; the page asks twice and names the server and its running workloads; that server checks again and records it. A MOS system update is not offered (D-069).

- **CPU and memory per workload, and a suggested destination (F-10).** The Node view's workload list shows each container's and project's CPU and memory, read every 10 seconds from the kernel ("—" when not read). The move plan names the linked server it would pick, with what each would keep free after the move and why others are left out; the choice stays with you (D-068).

- **Placement tags and workload rules (F-09).** Under **Manage → Moves → Placement tags**, give servers tags such as `ssd` or `gpu`, and workloads rules: tags the destination needs or must avoid. A move to a server that does not meet the rule is refused before anything stops, and that server stays in the move list, greyed, with the reason. An evacuation moves the other workloads and names each one left behind. Console: `nodecontrol-ctl placement` (D-067).

- **Servers your linked servers know, and removing a server everywhere (OL-027).** **Manage → Pairing → Ask linked servers** lists servers linked to one of your linked servers but not to this one, with the normal **Pair** (the code is still compared on that server). Under **Linked servers**, the new box **When I remove a link, also tell the other linked servers** makes the other servers show "Remove it here too?" with **Remove link** and **Dismiss**. Nothing is added or removed on another server until its administrator chooses. Console: `nodecontrol-ctl suggestions` (D-066).

- **Documentation: who can read the page's figures, and which address a server picks (OL-035, OL-026).** MOS's own source shows that only a MOS administrator can run the plugin's queries, so the read-only queries keep needing no extra session (D-064). A server with several LAN addresses still asks instead of guessing when its address changes (D-065). No change in behaviour.

- **Storage health on the Cluster view (OL-046).** A new **Storage health** card shows, for every server that answers, each disk's temperature and sector counts as MOS's disk monitor last recorded them, each SnapRAID pool's last sync, scrub and check, and when each pool will be full at its rate of the last two weeks. It reads only what MOS already records, never wakes a sleeping disk and never shows or sends serial numbers. **Manage → Notifications** has two new choices, off by default: a pool with parity that has had no successful sync for a number of days, and a pool expected to be full within 14 days. Console: `nodecontrol-ctl storage` (D-063).

- **Metrics export: choose how often the file is written (OL-045).** The new optional setting `metricsExportSeconds` (15 to 3600, default 60) in `settings.json` sets how often the Prometheus export file is written, so the pool's disks can sleep between writes. There will be no HTTP `/metrics` endpoint: it would open a new port for numbers the file already gives (D-062).

- **Notifications: optional wait after a start (OL-041).** **Manage → Notifications** has a new choice, **After this server starts, wait 10 minutes before calling a linked server offline**. With it, servers that start together after a power cut no longer send an "is not answering" notice followed by "is answering again" for a server that only needed longer to come up. A server that was answering and then stops is still announced after three missed answers. Off by default; nothing changes unless you choose it (D-061).

- **A workload that does not start on the destination now says why.** Instead of "lxc-start operation failed with status 1", the task and the Moves view name the reason in plain words (for example "its network device could not be set up") and where to look on that server: LXC's own log of the attempt, kept in a root-only folder of the plugin's storage, or the Docker command to run for a Compose project. The page never shows the log's text.
- **"Component could not be loaded" after an update is gone.** MOS keeps a plugin's entry file in the open browser tab's memory. After an update, that old entry asked for page files whose names held a content hash, and the update had deleted them, so MOS showed "Component could not be loaded" until the page was reloaded. The page's files now have fixed names, so they still exist after an update. When the page in a tab is older than the plugin installed on the server, the page now says so and offers **Reload the page**.
- **A moved LXC container keeps its MOS description and web-UI link.** MOS stores both as comment lines in the container's configuration, and a move used to leave them behind. They now move with the container. The container's position in the source server's MOS list does not move: on the destination MOS lists it last, by name. If the destination runs an older version, the move goes ahead without the description and link, as before. A container with a description or link that was prepared with an older version must be prepared again. (Review before merging: a note can no longer hold a character that some readers treat as a line break.)
- **The Activity view now records link changes made at the console, and the cluster report holds the timeline (OL-044).** `nodecontrold peers accept` and `revoke` used to change the links without a trace. They now leave a note that the agent writes into the Activity view (as done at the console) when it starts or reloads its links, also when the change was made while the agent was stopped. **Download cluster report (JSON)** now includes the merged Activity timeline of every server that answers, and says which servers did not (D-060).

## 0.9.20 (public test release)

- **A moved LXC container now starts on the destination (found in the lab on 0.9.19).** The plugin wrote the container's settings in alphabetical order, which put the network device's `type` after its `link`. LXC needs the type first, so it dropped the link and refused to start the container ("lxc-start operation failed with status 1"). The copy was complete and nothing ran twice, but the move could not finish. The settings file now has the include first and each network device's type before its other keys. A workload prepared with an older version must be prepared again, because the approved settings file is written in the new order.

## 0.9.19 (public test release)

- **One word for each thing on the plugin page (OL-060, words).** The page said "node", "peer", "paired" and "server" for the same things. It now says **server** for a MOS computer, **this server** for the one whose page is open, **linked server** for another server with a saved link, and **Server ID**, **Plugin storage** and **Key fingerprint** where it said Node ID, Log pool and Key. The view tab **Node** is now **Server**; the Manage sections are **Pairing**, **This server**, **Linked servers**, **Workloads**, **Moves**, **Notifications** and **Tasks**. Workload kinds are written out (**LXC container**, **Docker container**, **Compose project**), and task operations and states are words (for example "Permanent deletion of retained source data", "Succeeded"). **Reconcile move** is now **Resume interrupted move**, **Remove retained source data** is **Permanently delete retained source data**, **Check placement** is **Check whether this move can run**, **Copy report** is **Copy this view**, and the Dashboard link says **Open MOS NodeControl**. Every confirmation and result names the server it acts on, and a move names both servers. Removing a link names both servers, shows the address and the full key fingerprint, and says that other links are unaffected. Console commands, setting names, the requests the page sends and the downloaded JSON report are unchanged. The messages written by the agent itself use the same names ("use Resume interrupted move", "remove this server under Linked servers").
- **Manage laid out by task (OL-060, layout).** Unfinished setup (storage pool, cluster address) is a **Set up this server** card above the views instead of a section. **Pairing** lists only servers not yet linked. **Linked servers** is one table with every linked server: status, address, plugin and MOS versions, CPUs, memory and pool space, key fingerprint, linked since, last seen and **Remove link**. **Workloads** lists every server's workloads with their type and server; **Start**, **Stop**, **Restart** and the move form act on the chosen source server, and **Workloads in Manage** on a Server view card opens it with that server chosen. **Moves** separates moves to resume from completed moves with retained source data (where **Permanently delete retained source data** is) and completed moves whose source data is deleted, and holds move storage limits and maintenance and evacuation. The outcome of an action, or the reason nothing was done, is shown beside that action instead of above the sections. The narrow phone layout is unchanged (OL-053).

## 0.9.18 (public test release)

- **Move a workload in one step (Automatic), or step by step (Advanced).** Under **Manage → Node controls** there is a new **Move a workload** section. In **Automatic**, pick an LXC container or a Compose project and a destination, choose **Plan the move**, read the plan and confirm once. The plan works out the memory to reserve (the workload's own limit, moved unchanged, or measured use plus a margin; never a new limit), the archive and unpacked-data sizes, what is created on each server and when the workload stops, and runs the destination's checks before anything is changed. It lists what ties the workload to this server (networked mounts or volumes, host folders, devices, fixed addresses in the configuration, ports in use on the destination) with what to do about each. A workload with a networked connection is still refused. The move then runs preparation, the placement check and the move as one task and stops at the first refusal, saying where the workload is. Every check of a step-by-step move still runs. **Advanced** is the old three steps, filled in from the plan. Servers that cannot take a move are listed greyed with the reason. Both servers need this version to plan; an older destination is named, and Advanced still works with it (OL-059, D-045, D-046).

## 0.9.17 (public test release)

- **Moves work on a stock MOS 0.6.4 server (OL-061).** The first real move was refused with "runtime directory is writable by another identity": MOS makes a pool's folder owned by its `mos` account, the `lxc` folder writable by everyone and container folders writable by their group, and the plugin's folder rule refused all three. The plugin now opens every folder it uses one step at a time without following links, checks what it opened, and keeps working through what it opened instead of looking the name up again; each kind of folder has its own rule. MOS's folders stay exactly as MOS made them; the plugin changes nothing on them. Its own folders on the pool must belong to root with mode 700. Around every `lxc-*` and `docker compose` call it checks that the folders it named are still the ones it checked, and stops (workload fenced, nothing moved) when one was swapped. New refusal messages are listed in [docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md); what remains possible because MOS runs containers from a world-writable folder is in [docs/THREAT-MODEL.md](docs/THREAT-MODEL.md) (D-044). Tested locally on a copy of the stock layout; not yet run on a MOS server.

## 0.9.16 (public test release)

- **Security: control messages between servers are now signed by the root part of the agent.** Since 0.9.15 the part of the agent that talks to the network runs without root. One gap was left and written down then: if that part were ever taken over, it could have made its server start a workload that another server still ran, or made a move look finished so that removing the retained copy deleted the only one (OL-052). Now each server's root process signs its control requests and answers and checks the other server's signature; the network part only carries them. A forged move, a forged placement and a forged answer are refused. **What you will notice:** workloads move only between servers that both run this version or later. Between this version and 0.9.15 or older, a move, a placement and **Remove retained source data** are refused with "update MOS NodeControl on it first"; a move to an older server stops before anything is stopped or fenced. Update every server before moving workloads. Starting, stopping and viewing workloads on an older server still works. A server that was paired once cannot come back under another key. A refused message, and an unsigned one that was still accepted from an older server, are shown in the Activity view ([docs/PRIVSEP.md](docs/PRIVSEP.md), "Signed control messages"; D-041).
- **Optional: a server can lock pairing by itself.** Under the pairing lock in **Manage → Setup and pairing** there is a new choice, **Lock pairing by itself**: Never (as delivered), or 15 minutes, 1 hour, 4 hours or 24 hours after the last pairing. With a time chosen, the page says when pairing will lock; when the time comes the server locks pairing exactly as **Lock pairing** does, the page says that the server did it and when, and the Activity view records it as done by the server. Unlocking gives the full time again. Nothing changes on a server where you do not choose a time ([docs/PAIRING.md](docs/PAIRING.md), D-039, OL-030).
- **Notifications: task results, and a record of settings changes.** **Manage → Notifications** has a new choice, "Tell me when a task on this server finishes or fails" (the notice the `notifyTasks` setting already gave; that setting keeps working). A change of the notification settings is now written to the Activity view, with the settings as they are after the change (D-040, OL-041).
- **Pool percentages now match what MOS and `df` show.** The plugin counted the space a filesystem keeps back for the system (5 % on ext4) as used, so a nearly empty pool read about 5 points too full (7 % where MOS showed 2 %). The percentage is now the space in use out of the space that can be used: an empty pool is at 0 % and a pool that refuses the next write is at 100 %. The Node view shows the reserve per pool and says what the percentage means. **The pool-full notification limit uses the same figure**, so on a filesystem with a reserve a limit is reached slightly later than before: with a 5 % reserve and a limit of 90 %, when 9.5 % of the pool's size is still available instead of 10 %. What changes more is the figure shown beside the limit, which no longer starts at 5 % on an empty pool. Servers on 0.9.15 or earlier do not send the reserve and are shown as before until they are updated (D-038).
- **"Not read yet" instead of an empty pool value after a boot.** For the first seconds after a boot MOS has not mounted the pools when the plugin starts. A server's card then says **not read yet**, the cluster total says how many servers it leaves out, and the agent now looks for pools every 10 seconds instead of once a minute until they are there.
- **The MOS version is read strictly when `jq` is missing.** The plugin checks the MOS version before it starts. On a server without `jq` it used to take the first `version` it found in the release file, which could be another component's. It now reads only the MOS entry and refuses a file it cannot read for certain. MOS ships `jq`, so nothing changes on a normal server (OL-022, D-042).
- For packagers: the supported MOS versions are now one line in `SUPPORTED_MOS`; `make supported-mos` updates the four files that need them and `make test` fails when they differ ([docs/COMPATIBILITY.md](docs/COMPATIBILITY.md), "Adding a MOS version"; OL-038). The version check itself is unchanged. The page's build file was rewritten from the build tools' own documentation; the built page is the same, byte for byte (OL-010).
- For packagers: `make reproducible` builds the release files twice and fails when they differ; `make package ARCH=arm64` and `make test-package ARCH=arm64` build and check an arm64 package (releases stay amd64 for now; OL-020, OL-021).
- New reference: [docs/SETTINGS.md](docs/SETTINGS.md) lists every key of the optional settings file with its default. [docs/INSTALL.md](docs/INSTALL.md) now says what to do before going back to 0.9.8 or earlier on a paired server (OL-019, OL-028).
- **Copy a page as text.** Every view has a **Copy report** button at the top. It puts what the view shows on the clipboard as plain text: the view's name, the server, the versions, the time, then every value, state, message and table row on the screen, with buttons written as `[Pair]` and the chosen tab as `[Cluster: selected]`. Charts are written in words (newest, lowest and highest value per server). Selecting part of the page and copying gives the same text form, and select-all now includes button labels. The report holds only what the page already shows: key fingerprints stay shortened, and password fields, hidden sections and browser storage are never read. Where the browser does not allow clipboard access (MOS over plain HTTP), the report appears in a text box to copy by hand (OL-055).
- **Manage is now one section at a time.** The long Manage page is split into sub-tabs: Setup and pairing, This node, Paired nodes, Workloads, Node controls, Notifications and Tasks. The page remembers the section you used last. A tab shows a count when something waits in it (pairing requests, a move to finish, tasks under way, warnings), and a new pairing request is also announced above the sections with a button that opens it, so it is not missed from another section. Messages about what you just did appear above the sections. A section is offered only while it has something to show, and an unfinished setup always opens on Setup and pairing.
- **Remove a link where the server is listed.** In **Manage → Servers on this network**, the row of a paired server now has a **Remove** button after its state. It does exactly what **Remove link** under Paired nodes does: the same question, the same administrator requirement, the same messages. The table also shows each server's key in short form, when it was last heard, and since when it is paired. On a phone the rows stay stacked; it becomes a table once it has room for seven columns.
- Development: `make hygiene` now fails when the source archive MOS downloads for a release would pass 5 MiB packed, half of MOS's 10 MB limit (OL-018; it is 0.6 MB today).

## 0.9.15 (public test release)

- **Usable from a phone.** The plugin page and the Dashboard card are now laid out for a phone first: from 320 px up there is one column and no sideways scrolling, wide tables turn into stacked rows (label above value), and every button, switch and field is at least 44 px high with 16 px text so phones don't zoom in. Pairing on a phone gets large pairing codes, each request in its own box and a full-width Approve button. A chart's values open with a tap and close with a second tap or a tap elsewhere. The card now writes out each server's CPU and memory percentages and says "offline" or "update needed" in words. The layout follows the room the plugin gets inside MOS (CSS container queries; Chrome or Edge 105, Safari 16, Firefox 110 or later; older browsers get the phone layout at every width) and never styles MOS's own page. Checked by rendering every view locally; not yet seen on a phone inside MOS (OL-053). Details: `docs/CLUSTER-DASHBOARD.md`, "Layout".
- **Versions at a glance on the Cluster view.** A new **Versions** section lists, for every server, its MOS version, its MOS NodeControl version and whether its own MOS NodeControl supports that MOS version. It warns when servers run different versions of MOS NodeControl, or when a server is on a MOS version its MOS NodeControl does not list (its agent would not start after a restart), and reminds you to check support before updating MOS. Every server now also reports the MOS versions it supports; a server on 0.9.14 does not, and is shown as "not reported". Read-only; no update is started and nothing is fetched from the internet.
- **Chart history survives a restart, and reaches back 7 and 90 days.** Each server now also keeps 7 days of history in 5-minute points and 90 days in hourly points, and saves its history to the selected pool every 10 minutes and when the plugin stops. After a restart or reboot the charts continue, with a gap for the time the server was off. The Cluster and Node views offer **7 days** and **90 days** next to 1 hour and 24 hours. Nothing is written to the boot disk; a server without a pool keeps history in memory as before. Saving every 10 minutes keeps the pool's disks from sleeping: set `"historySaveMinutes"` (1 to 1440) in the plugin settings to save less often, or `"saveHistory": false` to turn it off. Servers on 0.9.14 keep working and show their 1-hour and 24-hour history only. Planned for after 1.0 (F-05) and brought forward; not yet run on a MOS server.
- **Optional metrics file for outside monitoring.** Set `"metricsExportFile"` to a file name ending in `.prom` in a folder on a pool, and the server writes its own current readings there once a minute in the Prometheus text format (for node_exporter's textfile collector and similar tools). Off by default, no network port. The folder must exist, belong to root and be writable only by root. Details: `docs/CLUSTER-DASHBOARD.md`.
- **Notifications when nobody is watching (off until you turn them on).** New section **Manage → Notifications**. A server can send a MOS notification when a paired server stops answering (after about 3 minutes) or answers again, when its pool is fuller than a limit, its CPU hotter than a limit, its memory nearly used up, or its selected pool is not mounted. When several servers watch, only one sends the notice about a server that went away; you can also choose the sender. The same thing is announced at most once an hour, with one notice when it ends. **Send test notification** shows whether MOS delivers notices on your server. Each alert also appears on the Activity view. While the offline notice is on, a server asks each paired server once a minute whether it is there (two small requests a minute on three servers); with it off, nothing new runs. Servers on 0.9.14 can be watched but don't watch. Console: `nodecontrol-ctl alerts`. Details: `docs/ALERTS.md`. This was planned for after 1.0 (F-01) and brought forward; not yet run on a MOS server.
- **Optional 10-digit pairing code.** For a network you trust less, add `"longPairingCode": true` to a server's plugin settings. Every pairing with that server then shows a 10-digit code (`123 456 7890`) on both pages instead of six digits, and both pages say so. It is off by default and nothing changes for servers that don't set it. The longer code is never quietly replaced by the short one: a server on 0.9.14 or older cannot pair with a server that has the setting on, and the page says which server to update. The Activity view notes when a pairing used the 10-digit code.
- **A paired server can change its LAN address without being paired again.** When a server gets a new address (for example a new DHCP lease), it notices within a minute, starts listening on the new address and tells the servers it is paired with. Each of them connects to the new address and records it only if the same server (same key) answers there. Servers also notice a paired server announcing itself from a new address. The Activity view shows "Address changed". This works while pairing is locked, because no server is added. A link with a server still on 0.9.14 has to be removed and paired again as before, and so does a server that moves to another subnet.
- **New Activity view: what happened, on every server.** Each server now keeps a record of pairing requests, approvals and declines, servers added and removed, pairing locked or unlocked, workload controls enabled or locked, approved move profiles and every task. The new Activity tab shows the records of all paired servers in one list, newest first, each line marked with the server it came from; a server that does not answer or runs an older version is named as missing. Entries say "Administrator on server X", never a MOS user name. The record is kept on the selected pool for 90 days or 10,000 entries (in memory without a pool). Console: `nodecontrol-ctl activity cluster`. A server on 0.9.14 keeps working with a newer one; it just has no record to show. This was planned for after 1.0 (F-04) and brought forward.
- **The part of the agent that talks to the network no longer runs as root.** The agent now runs as two processes: `nodecontrold` (root, as before) and `nodecontrold network`, an unprivileged process that does all the listening, discovery, pairing and talking to other servers. It cannot read the node's private key or the state files, and reaches the root process only through a short, fixed list of checked requests. With pairing locked, it cannot add a server. Nothing on disk changes, so an update from 0.9.14 needs no migration and a downgrade still works. `nodecontrol-ctl status` shows the state as `network_process`. If the network process dies, the agent starts it again; workloads and tasks are not affected. Setting `"privsep": false` in the plugin's `settings.json` switches back to one process, for diagnosis. Details: `docs/PRIVSEP.md`. Not yet run on a MOS server.
- **Clear message when MOS is newer than the plugin supports.** After a MOS update to a version this plugin version doesn't list, the agent doesn't start (unchanged), and the page used to show only "Agent not running". It now says which MOS version the server runs, which versions are supported, and that the node identity and pairings are kept until a plugin release adds that version.
- **CPU steal time shown separately.** On a virtual machine whose host is busy, part of "CPU busy" is time taken by the host. The Node view now shows that part as "Taken by the host (steal)" when it is above zero. "Busy" itself is unchanged.
- **Fixed: a rare data race when the agent stops** while a paired server is still talking to it (background pairing work could be started while shutdown was waiting for it to end). Found by the race detector.
- **Fixes from a code review of the work since 0.9.14.** Notification settings now apply when the pool holding them mounts after the agent started (they used to stay off until a restart). A pairing request with a 6-digit code that was waiting when you turned on `"longPairingCode"` is closed or withdrawn after the restart instead of completed with the short code; choose Pair again. The activity record now stays within 90 days and 10,000 entries also on a server where most activity is tasks. The network process can no longer get the root process to sign anything that reads as an enrollment invitation. Known limit, written up for a decision (OL-052): with two processes, keep workload controls locked when no move is running, and check a moved workload from another machine before removing retained data.
- Development: `make test` stops at once with a clear message when the test folder's path is too long for Unix sockets (OL-040); the GitHub Actions used by CI and the release build are pinned to commit hashes (OL-017).
- Still a test build: not yet accepted on real MOS servers. Nothing in this release has run on a MOS server.

## 0.9.14 (public test release)

- **Supports MOS 0.6.4-stable** as well as 0.6.3-stable. Before, a MOS system update to 0.6.4 left the plugin refusing to install or start. Every version check (the plugin hooks, the agent, the one-command installer and `tools/preflight.sh`) now accepts both. MOS's public 0.6.4 notes and source show no change to how plugins are installed or run, but 0.9.14 has not yet been run on a 0.6.4 server.
- When MOS is not supported, the message now lists every supported version.
- No other changes from 0.9.13.

## 0.9.13 (public test release)

- **Fixed: the dashboard stopped with "Metrics are not updating: … incoming.t is null".** Found in the first run of 0.9.12 on real MOS servers. Whenever a paired server had no new chart point since the page last asked (the usual case between two samples), the agent sent an empty history answer in a form the page could not read, and the Cluster view, Node view and Dashboard card stopped updating. The agent now always sends an empty list, and the page accepts an empty answer in either form, so a page served by 0.9.13 also works while other servers are still on 0.9.12.
- **The one-command installer removes older version folders** once the new version is running with the same node identity, as MOS's own update does. Before, every update left the earlier folder (a full package each) on the boot disk. Folders left by earlier updates are removed by the next run.
- Still a test build: not yet accepted on real MOS servers.

## 0.9.12 (public test release)

- **Cluster dashboard.** The page now opens on a **Cluster** view: a summary of every paired server, one history chart with a line per server (CPU, memory or network; 1 hour or 24 hours), and a card per server with CPU, memory, pools, load, CPU temperature, network, uptime and workloads.
- **Node view.** One server in detail: hardware, a bar per core, history for CPU, load, memory and network, disks, pools and workloads.
- **A card on MOS's Dashboard** shows how many servers are online with a CPU and memory bar for each, and links to the page.
- **Manage** holds everything the page had before (setup, pairing, workload controls, moves, tasks), unchanged. The "Cluster resources" strip is gone; the Cluster view replaces it.
- Each server measures itself every 10 seconds from `/proc` and `/sys` and keeps 1 hour and 24 hours of history in memory only. Servers exchange the numbers over their existing paired link (`GET /v1/metrics`, paired servers only), and only while a page or the Dashboard is open. No new port. What paired servers see of each other is listed in `docs/SECURITY.md`.
- A paired server on an older version keeps working and shows "Update MOS NodeControl on this server for full metrics".
- Console: `nodecontrol-ctl metrics local`, `metrics cluster`, `metrics node ID`.
- There is no NodeControl entry in the MOS sidebar: MOS does not let plugins add one (`docs/CLUSTER-DASHBOARD.md`).
- Includes the pairing lock listed under 0.9.11 below; 0.9.11 was not published as a separate release.
- Still a test build: not yet accepted on real MOS servers. Whether MOS 0.6.3-stable shows the Dashboard card is one of the things to check.

## 0.9.11 (public test release)

- **Lock pairing.** A new switch on the page (and `nodecontrold pair lock` / `unlock`). A locked server refuses every pairing request and every automatic link, offers no Pair buttons, and closes requests that were waiting. Existing links keep working, and the lock survives restarts and updates. Lock each server when your cluster is complete; unlock to add or replace a server.
- A server that asks a locked server is told so, with what to do.
- Still a test build: not yet accepted on real MOS servers.

## 0.9.10 (public test release)

- **Pair all.** One button asks every server listed under **Servers on this network** that is not paired yet. The page lists a code for each server; on each of them, check the code and choose **Approve**. As servers approve, they are introduced to each other, so every server ends up linked with every other.
- **Adding a server later.** A server in a cluster says when new servers are on the network; **Pair all** then asks only those. Pair all on the new server works too: after one approval the requests on the other members close by themselves.
- A waiting pairing request now closes on both servers as soon as the two are linked another way, and the page says so.
- New `docs/SECURITY.md`: what the six-digit code protects, what someone on the LAN can and cannot do, and what is not done yet.
- Console: `nodecontrold pair all`.
- Still a test build: not yet accepted on real MOS servers.

## 0.9.9 (public test release)

Pairing servers no longer needs addresses, pop-up windows or two pages open at once.

- **Automatic cluster address.** Each server picks the LAN address of the connection it uses to reach the router and shows it without a click. Docker and LXC bridge addresses are never used. The page asks only when a server has several possible addresses.
- **Servers on this network.** Servers announce themselves on the LAN with signed multicast packets and list each other on the page. **Refresh servers** asks again at once; **Scan network** finds servers on networks that drop multicast; **Pair by address** remains as a fallback.
- **Pair with a code.** Choose **Pair** next to a server; both pages show the same six-digit code. On the other server choose **Approve** within 10 minutes. MOS shows a notification about the request when it can. The agents talk to each other directly, so the request survives closed pages and agent restarts.
- **Introductions.** A server that is already in a group introduces a newly paired server to its other paired servers, so three servers need two pairings. Set `acceptIntroductions` to `false` on a server to require its own approval for every link. Set `discovery` to `false` to stop announcements.
- New read-only commands `nodecontrol-ctl discovered` and `nodecontrol-ctl pairing`, and `nodecontrold pair` for the root console.
- The peer listener (port 9443 on the cluster address) now runs before the first pairing and serves only the pairing routes to servers that are not paired. Protocol and limits: `docs/PAIRING.md`; threats: `docs/THREAT-MODEL.md`.
- The pairing registry file is now version 2. Existing pairings are kept on update. A downgrade to 0.9.8 on a paired server needs its pairings removed first.
- Still a test build: not yet accepted on real MOS servers. Multicast discovery in particular has only been tested on a simulated network.

## 0.9.8 (public test release)

- The plugin now installs the tools moves need, `zstd` and `acl` (`getfacl`, `setfacl`), using MOS's own extra-package list (`packages`). MOS installs them with the plugin from the Hub and again at every boot; the one-command installer does the same. A failed download never blocks the install.
- The pre-install check no longer fails when `zstd` is missing: it notes that the plugin installs it.
- Still a test build: not yet accepted on real MOS servers.

## 0.9.7 (public test release)

- The plugin page is built with Vue 3.5.47 (security update from Dependabot, pull request #1).
- New read-only pre-install check, `tools/preflight.sh`, runnable with one command from the MOS terminal.
- README and release plan rewritten for the public beta.
- Still a test build: not yet accepted on real MOS servers.

## 0.9.6 (first public test release)

- Published on GitHub. Install it from the MOS Hub by adding this repository, which is also its own Hub repository, or with the one-command installer `install.sh` attached to each release.
- No change to the plugin itself since 0.9.5. Still a test build: not yet accepted on real MOS servers.

## 0.9.5 (local development)

- Reopening a configured node in MOS shows its saved cluster address and makes pairing available immediately. The administrator can lock enabled workload controls even if the inventory becomes partial.
- The local CLI and service check each other's Linux process UID before exchanging administration requests. Startup and removal hooks check runtime directory and PID file ownership and permissions. The daemon rejects linked, shared and special lock files.

## 0.9.4 (private task recovery and authorization candidate)

- When MOS loses the response to a GUI action, the page checks the target task journal. Repeating an unconfirmed action from the same account and tab reuses the original request ID, including after refreshing the page.
- Task detail follows the operator’s latest selection when responses arrive out of order. A lost cancellation reply can be recovered from the existing task.
- Control and migration workers recheck session delegation and peer enrollment before new privileged phases. A withdrawn authorization before fencing leaves the source owner in place.

## 0.9.3 (private evacuation acceptance candidate)

- Evacuation checks combined memory, disk, mapped workload names and pinned MAC addresses before entering maintenance for a fresh batch. A blocked plan identifies the workload in the task history.
- Restarting an evacuation resumes existing transfers to the destination before starting additional moves.

## 0.9.2 (private migration acceptance candidate)

- Source preflight compares apparent workload size to the approved expanded-data limit before cutover. A node administrator can increase the archive and expanded limits from the plugin.
- An interrupted transfer resumes from its durable grant after relinquishment. The source records destination activation confirmation and shows it in the cluster view and report.
- After independently verifying the destination application, the source administrator can remove the retained data for a confirmed move. The destination checks the current workload owner, activation receipt and MOS running state. The source retains its fence and audit record.

## 0.9.1 (private candidate for v1 acceptance)

- The Windows kit stages boot files before changing the running package and verifies the existing node ID and fingerprint during upgrade.
- Graphical pairing retries dropped messages, detects a closed peer window and allows cancellation from either node. The cluster panel reports how many paired nodes have current workload inventory.
- Graphical LXC preparation supports a pinned-MAC macvlan interface on a matching active Ethernet parent. Both nodes check the interface during preparation and preflight.
- The importer keeps the verified archive descriptor through validation and restoration. It runs decompression and namespace validation with a restricted non-root identity.
- Debian and Windows packages include project, Go dependency and bundled browser library license notices.
- Cluster reports retain node health and inventory status separately and identify the reporting node and observation time in the filename.

## 0.9.0 (private candidate for v1 acceptance)

- Cluster resource tree with node hostnames, workload selection and a downloadable cluster report.
- First-install storage selection before generating a node identity. A separate public location record preserves the selected state path across uninstall and reinstall. Missing or changed recorded identities block startup.
- Graphical LXC preparation with optional destination rename. Graphical MOS Compose preparation validates a portable project, pins images, maps data, stages a gated destination and verifies the protected source.
- Evacuation preview, additional destination preparation, reconciliation of interrupted moves, and bilateral disconnection when the peer is reachable.

## 0.1.0 (private integration build)

- Connect an existing interactive MOS administrator login from the plugin. Select a mounted task pool and a local cluster address in the page.
- Add a node by its HTTPS address and approve in the other MOS window. The dashboards exchange signed invitations. Remove a local trust entry from its peer row.
- Enable and lock workload controls in the page. Filter inventory and prepare eligible LXC containers for offline migration.
- A Windows private installer verifies and stages the package, starts it immediately and checks the running version and identity.

## 0.0.2 (private rough-test build)

- Node resource observations, pinned mutual TLS discovery, reciprocal enrollment, local revocation and a peer dashboard. Acceptance on MOS is pending.
- Local MOS inventory and typed start, stop and restart for LXC, Docker and Compose, with signed dashboard commands and pool-backed task histories.
- Offline LXC and Compose migration, range-resumable transfer, source quarantine, owner epochs, preflight, maintenance and evacuation. The console registers local profiles and adopts source workloads.
- Optional terminal task notifications through the MOS notification socket.

## 0.0.1 (unreleased)

The "foundation" slice: prove that the scaffold produces a package MOS can install, start, keep alive across reboots and uninstall without losing the node's identity.

### Changed (before release)

- The plugin id is `nodecontrol`, not `mos-nodecontrol`, so MOS's two derived plugin names agree (DECISIONS D-001). The Debian package, file names, repository and module keep `mos-nodecontrol`.

### Added

- Repository scaffold: layout, conventions, `Makefile`, CI and release workflows, documentation.
- `nodecontrold`, a static Go agent: single-instance lock, size-capped log file (a mounted pool when configured, otherwise `/var/log`), persistent node identity (UUID plus ed25519 key, private key mode 0600), and `GET /health` on a Unix socket.
- `nodecontrol-ctl status`, the command the page runs through MOS's plugin query API.
- `functions` with the `pre_install`, `install`, `mos_start`, `plugin_update`, `mos_osupdate` and `uninstall` hooks. The agent starts fully detached and `mos_start` returns at once. A MOS 0.6.3-stable version gate sits in every hook.
- A one-page Vue status view.
- `.deb` packaging with `dpkg-deb`, an `.md5` checksum, and a side-loadable copy of the plugin folder.
- Hub repository template.
- Tests: Go unit tests for identity, health, config, logging, the MOS release reader and the run loop; shell tests that run the real agent through a harness imitating MOS's boot script; package, metadata and hygiene checks.

### Unreleased development verification tools

Read-only placement and evacuation previews, archive length and SHA-256 verification, a rootless filesystem metadata fixture and a model of the single-owner protocol are available for evaluation. The development dashboard has a mounted Vue test with a mock MOS host.
