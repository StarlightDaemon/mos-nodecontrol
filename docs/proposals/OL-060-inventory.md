# OL-060 inventory: every word on the plugin page and the Dashboard card

Written 2026-12-06 from the page source at `main` (0.9.16 plus documentation commits): `page/src/Plugin.vue`, `ClusterView.vue`, `NodeView.vue`, `ActivityView.vue`, `AlertsCard.vue`, `VersionsCard.vue`, `Widget.vue`, `page/src/locales/en.json` and the word tables in `metrics.js`, `activity.js`, `alerts.js`, `versions.js`, `autolock.js`. Nothing here changes the page; this is the input for [OL-060-proposal.md](OL-060-proposal.md).

How to read it: each table lists what the operator sees, where, and the console word for the same thing (`nodecontrol-ctl …`, the administrator action name sent through the sealed MOS session, or the control operation in a task). "—" means there is no console word. Words marked **(n)** use "node", **(s)** "server", **(p)** "paired" or "peer"; these are the trouble spots the proposal settles.

## 1. Page frame (every view)

| Where | Text | Console word |
|---|---|---|
| Page title | MOS NodeControl | — |
| Under the title (`en.json description`) | One control for independent MOS servers. View this **node** (n) and its **enrolled peers** (p). | — |
| Report bar | Copy report · "Report copied (N lines). Paste it where you need it." · "This browser did not allow copying here. Select the text below and copy it." · text box "Report text" | — |
| Unsupported MOS alert | This MOS version (X) isn't supported by MOS NodeControl Y yet. Supported: … Your **node identity** (n) and **pairings** (p) are kept; update the plugin when a release adds X. | `status` → `mos_compatible` |
| View tabs | **Cluster** · **Node** (n) · **Activity** · **Manage** | `metrics cluster`, `metrics node ID`, `activity`, — |

## 2. Cluster view (`ClusterView.vue`, `VersionsCard.vue`)

| Where | Text | Console word |
|---|---|---|
| Error line | Metrics are not updating: … | `metrics cluster` |
| Summary tiles | **Servers online** (s) N of M · CPU threads · Cluster CPU · Memory · Pool space ("without N **server(s)** not read yet") · Network in / out | `metrics cluster` |
| History card title | {CPU, Memory, Network} history · all **servers** (s) | — |
| Switches | Metric: CPU, Memory, Network · Time range: 1 hour, 24 hours, 7 days, 90 days | `--res fine|coarse|5m|1h` |
| Chart hints | History appears within a few seconds. · The 24-hour history fills in one point a minute. · … · CPU peak in each minute/5 minutes/hour | — |
| One card per server | server name · "**this server**" (s) · state chip (Online / Offline / Update needed) · "Update MOS NodeControl on this **server** for full metrics." · rows CPU, Memory, Pools ("not read yet") · facts: Load 1 · 5 · 15 min, CPU temperature, Network in / out, Uptime, MOS · plugin, Workloads | `metrics` |
| Pool hint (tooltip) | Pool percent: space in use out of the space that can be used, as the df command shows it. … | — |
| Versions card | Versions · columns **Server** (s), MOS version, MOS NodeControl version, Supports its MOS version · values Yes / No / Not reported (older MOS NodeControl) / Unknown (MOS version not known) · "this server", "not answering" · warning lines about different plugin versions or unsupported MOS · "Before updating MOS on these **servers**, check that MOS NodeControl supports the new version." | `metrics` → `supported_mos` |
| Single-server hint | Only this **server** so far. To add your other MOS **servers**, open [Manage] and choose **Pair all**. | — |

## 3. Node view (`NodeView.vue`) (n)

| Where | Text | Console word |
|---|---|---|
| Server picker | one pill per server: name · "this **server**" · "offline" · Time range switch | `metrics node ID` |
| Notes | Metrics are not updating: … · No **server** selected. · X is not answering. Showing what it last reported · last seen … · Update MOS NodeControl on this **server** for full metrics. It runs …, which reports only the figures below. | — |
| Card **System** | Host name · MOS version · Kernel · Architecture · Uptime · Started · Plugin version · **Node ID** (n) · Last seen | `status` |
| Card **Processor** | Model · Cores / threads (· N sockets) · and the further rows of the view (load, temperature, memory, pools with "N.N % used · X reserved", network, workloads; workload list "not available … choose Connect MOS session on that **server**") | `metrics node ID` |

## 4. Activity view (`ActivityView.vue`, `activity.js`)

| Where | Text | Console word |
|---|---|---|
| Filters | **Server** (s): All servers / each name · Kind of entry: Everything · Pairing and controls · Tasks | `activity` |
| Empty / loading | Nothing recorded yet. Pairing, lock changes, workload controls and tasks appear here. · Loading… · Activity is not updating: … | — |
| Entry titles | Asked to pair with · Approved pairing with · Declined pairing with · Cancelled the pairing request to · **Server added:** (s) · **Link removed:** · Pairing locked · Pairing unlocked · Refused an automatic link with · Workload controls enabled · Workload controls locked · **Move profile approved for workload** · Address changed: · Alert: · Alert ended: · Notification settings changed · Automatic pairing lock (set to … / turned off) · Refused a control message in the name of · Took an unsigned control message from (… "a **paired server**" (p)) · Task … : state · "X is not answering / is answering again" | activity kinds (`pairing-requested`, `peer-added`, `peer-removed`, `controls-enabled`, `profile-approved`, `control-refused`, `control-unsigned`, …) |
| Alert words | Pool space is running low / back under the limit · Memory use is over the limit / back under · The selected pool is not mounted / mounted again · Test notification sent | alert keys |
| By-line actors | Administrator · Console · This **server** · A **paired server** (p) · Unknown | actor words `administrator`, `console`, `server`, `peer` |
| More / footer | Show older entries (N more) · Each **server** keeps its own record for 90 days or 10,000 entries and reports only about itself. Entries never name a MOS user. | — |

## 5. Manage view (`Plugin.vue`)

### 5.1 Sub-tabs and frame

| Text | Shown when | Console word |
|---|---|---|
| **Setup and pairing** · **This node** (n) · **Paired nodes** (n, p) · **Workloads** · **Node controls** (n) · **Notifications** · **Tasks** | each only while it has something to show | — |
| Tab counts (screen-reader words) | pairing request(s) waiting · warning(s) · move(s) to finish · task(s) under way · has a message | — |
| Notice above sections | X wants to pair with this **server**. / N **servers** want to pair with this server: … · [Show pairing requests] | `discovered` |

### 5.2 Setup and pairing (card title **Cluster**)

| Element | Text | Console word |
|---|---|---|
| HTTP page | Open the secure MOS page to pair **servers** and manage workloads. [Open over HTTPS] | — |
| Setup | Choose storage for this **node's** (n) identity, tasks and migrations to finish setup. · [Choose storage] / [Connect MOS session] · [Enable workload controls] / [Lock workload controls] · "Storage for tasks and migration" list "Select mounted pool" · [Use pool] | admin `pools`, `pool`, `discover`, `enable`, `lock` |
| Messages | Select the pool this **node** should use. · Mount an ext4 pool in MOS, then choose storage again. · Connected to MOS. Workload discovery is available. · Mount an ext4 pool in MOS, then connect again to configure task storage. · Storage saved. The agent is restarting. Connect your MOS session again when this **node** shows Healthy. · Workload controls locked. / Workload controls enabled on this **node**. · confirm "Allow **enrolled peers** (p) and administrators to control workloads on this **node** using your current MOS session?" | — |
| Address | **Cluster address** · … · This **server** has more than one LAN address. Choose the one other MOS **servers** use to reach it. · No LAN address was found on this **server**. … · [Change address] · The address can be changed until this **server** is **paired** with another. · "Select address" · [Use address] · Cluster address saved. Other **servers** on this network appear below within a minute. | admin `address` |
| Pairing lock | Pairing is locked: this **server** refuses pairing requests and automatic links. Existing links keep working. · Pairing is unlocked: other **servers** can ask to pair. Lock it when your **cluster** is complete. · [Lock pairing] / [Unlock pairing] · **Lock pairing by itself**: Never (lock it yourself) / 15 minutes / 1 hour / 4 hours / 24 hours after the last pairing · lines from `autolock.js` | admin `pair-lock`, `pair-unlock`, `pair-autolock` |
| Long code | This **server** asks for 10-digit pairing codes (the setting "longPairingCode" is on). A **server** on 0.9.14 or older cannot pair with it. | setting `longPairingCode` |
| Server list | **Servers on this network** (s) · columns Server, Address, Version, Key, Last heard, **Paired since** (p), State · "found by scan" · states Not paired [Pair] · **Paired** (p) · Waiting (code N) · Wants to pair: see Pairing requests below · Key changed: do not pair. … remove its old entry under **Paired nodes** … · Clock differs from X: … · Incompatible version: … · [Remove] (aria: "Remove the link with X") | `discovered`; admin `pair`, `remove` |
| Discovery notes | Scanning this network… · Automatic discovery is turned off in this **server's** settings. · Automatic discovery could not start (…). · Automatic discovery needs an IPv4 cluster address. Use Pair by address. · No other **servers** found yet. … · Choose Scan network, or use Pair by address. · No **servers** answered. … | setting `discovery` |
| Bulk | N new **server(s)** on this network. Choose Pair all to add it/them to this **cluster**. · [Pair all (N)] · [Refresh servers] · [Scan network] · Asked N server(s). Not asked: … | admin `pair-all`, `scan`; `discovered refresh` |
| Outgoing | **Waiting for approval** · Open MOS NodeControl on each **server** below, check that it shows the same code as here, then choose Approve there. Each **server** has its own code. · X · code N · 10-digit code · not answering right now, still trying · N min left / N s left · [Cancel] · Cancelled the request to X. Nothing was changed. | admin `pair-cancel` |
| Incoming | **Pairing requests** · X (address) wants to pair · code · Approve only if the page on X shows the same code. · [Approve] [Decline] · Approved, waiting for X to finish. … · **One-sided pairing**: X never finished. Remove X under **Paired nodes**, then pair again. · Approved X. It finishes by itself in a few seconds; then it appears under **Paired nodes**. · Declined X. Nothing was changed. | admin `pair-approve`, `pair-decline` |
| Manual | [Pair by address] · Use this when a **server** is not listed. Enter its LAN address as shown under Cluster address on that **server**. · "Other server's address" · [Pair] | admin `pair` with `address` |
| Footer | [Download cluster report] · Inventory synchronized with N of M **paired nodes** (n, p). · Current **peer** inventories (p): N of M. N offline. N awaiting complete MOS inventory. Local inventory incomplete. | — |

### 5.3 This node (n)

| Element | Text | Console word |
|---|---|---|
| Card title + chip | **This node** · Healthy / Starting / Degraded / Agent not running / Cannot reach the MOS API · [Refresh] | `status` |
| Rows | **Node ID** (n) · **Key fingerprint** · Plugin version · Agent uptime · MOS version (not supported / unknown) · Logical CPUs (· 1-minute load) · Memory available ("X of Y GiB") · Pool space available · **Log pool** ("not configured / mounted / not mounted / unknown") | `status` |
| Warnings / footer | Warnings · Last updated | `status` |

### 5.4 Paired nodes (n, p)

| Element | Text | Console word |
|---|---|---|
| Card title | **Paired nodes** | `peers` |
| Columns | **Node ID** (n) · Status · MOS version · Logical CPUs · Memory available · Pool space available · Last seen | `peers` |
| Row | name, node ID, "· added via X" / "a **server** that is no longer **paired**" · [**Remove link**] · status "Offline · showing last observation" | admin `remove` |
| Confirm / result | Disconnect this **node** from <address>? · Both **nodes** removed this link. · Local link removed. The **peer** was unreachable. Remove its remaining entry when it returns. | — |

### 5.5 Workloads

| Element | Text | Console word |
|---|---|---|
| Card | **Workloads** · Filter workloads (Name, **node**, kind or state) · per server: name, "Offline · showing last observation" · Local MOS inventory access is locked. · Inventory unavailable for … · Workload inventory unavailable. · No workloads reported. · columns **Type**, Name, Status, Compose | `workloads`, `peers` |

### 5.6 Node controls (n)

| Element | Text | Console word |
|---|---|---|
| Card title | **Node controls** · <name> | `control <node> status` |
| Picker | **Node** (n): **This node** / each reachable **paired server** | — |
| State line | Maintenance mode / Accepting workloads · MOS write access unlocked / Read-only discovery | `control status` (`maintenance`, `unlocked`) |
| Moves in flight | <name> · phase (Securing the source · Source fenced, awaiting destination preparation · Ownership transferred, awaiting activation confirmation · Activation confirmed · Retained source data removed after verification) · <destination> · [**Reconcile move**] · [**Remove retained source data**] | control `move`, `remove-retained` |
| Limits | **Migration storage limits** · Increase this **node's** limits for a prepared workload. A move uses the limits approved on both **nodes**. · Workload (Select workload) · Archive limit (MiB) · Expanded limit (MiB) · [Save increased limits] | control `increase-storage` |
| Maintenance | [Enter maintenance] / [Leave maintenance] | control `maintenance-on`, `maintenance-off` |
| Workload rows | <kind> · <name> [start] [stop] [restart] | control `start`, `stop`, `restart` |
| Move | **Move to** (Select destination) | — |
| Prepare LXC | **Prepare an LXC container for migration** · Select a container and destination. Preparation keeps it on the source and installs the ownership check used during a move. · Container · Destination container name ("Keep source name") · Required RAM (MiB) · Maximum archive (MiB) · Maximum expanded data (MiB) · [Prepare container] | control `prepare-lxc` |
| Prepare Compose | **Prepare a Compose project for migration** · Choose a running project. Its images must be available by digest on both **nodes**. … · Project · Bind data directory, relative to the source pool ("Leave empty for named volumes only") · the three budgets · [Prepare project] | control `prepare-compose` |
| Per prepared workload | [**Check placement**] · [**Move** <name>] | control `preview`, `move` |
| Whole server | [Preview evacuation] · [Evacuate eligible workloads] | control `preview-evacuation`, `evacuate` |
| Confirm dialogs | "<Verb> <name> on <server> to <server> as <name>?" with: Resume the recorded transfer from its last durable step. · Confirm only after checking the application and its data on the destination. This permanently deletes … · Approve archive and expanded limits of … on this **node**. · MOS will redeploy the source project and stage a stopped copy on the destination. · The source will keep running with an ownership check installed. · The source will stop while its data is copied. The destination starts after ownership transfers. · Any interrupted moves to this destination resume first. … Verbs: Resume the move of · Permanently remove the retained source data for · Increase the migration storage limits for · Prepare · Move · Evacuate eligible workloads · Enter/Leave maintenance · Start · Stop · Restart · Cancel task | — |
| Results | Task recorded · <id> · Task updated · error text | — |

### 5.7 Notifications (`AlertsCard.vue`, `alerts.js`)

| Element | Text | Console word |
|---|---|---|
| Card | **Notifications** · Notification settings could not be read: … · Everything here is off until you turn it on. Notifications go to the MOS notification list of the **server** that sends them. | `alerts` |
| Peer notice | Tell me when a **paired server** (p) stops answering or answers again · hint about asking once a minute · Which **server** sends that notice: Automatic (one **server** is chosen) / Always this **server** / Never this **server** | settings `peers`, `send` |
| Limits (fieldset **This server**) | The pool is at least this full (%) · The CPU is at least this warm (°C) · Memory in use is at least (%) · The selected pool is not mounted · Tell me when a task on this **server** finishes or fails · A task is a start, stop, restart or move of a workload. The notice comes from the **server** that ran the task. | settings `pool_percent`, `cpu_temp_c`, `memory_percent`, `pool_missing`, `tasks` (`notifyTasks`) |
| Buttons / state | [Save notification settings] · [Send test notification] · Watching N **paired server(s)**. … · No **paired server** to watch yet. · Limits for this **server** are checked once a minute. · Nothing is being watched. · active list "since …" | admin alerts save/test |

### 5.8 Tasks

| Element | Text | Console word |
|---|---|---|
| Card | **Task history for selected node** (n) · No recorded tasks. · columns Operation, Status, Progress, Last updated · task detail "<operation> · <actor>" with timed events · [Cancel queued task] | `tasks`; `control <node> history|detail|cancel` |
| Operation and state words shown raw | `prepare-lxc`, `prepare-compose`, `preview`, `move`, `evacuate`, `preview-evacuation`, `remove-retained`, `increase-storage`, `start`, `stop`, `restart`, `maintenance-on`, `maintenance-off`; queued, running, succeeded, failed, cancelled | same |

## 6. Dashboard card (`Widget.vue`)

| Text | Console word |
|---|---|
| Loading… · Finish setup in NodeControl. · N of M **server(s)** online · per server: name, "offline" / "update needed", CPU, Mem bars · "+N more" | `metrics cluster` |

## 7. Words for one thing, counted

| Thing | Words used today |
|---|---|
| One MOS computer running the plugin | **node** (This node, Node view, Node ID, Node controls, Paired nodes, "this node's identity"), **server** (Servers online, Servers on this network, this server, Server filter, Notifications), **peer** ("enrolled peers", "peer inventories", "The peer was unreachable"), host name |
| The computer the page is open on | This node · this server · local |
| Another computer that is linked | paired node · paired server · enrolled peer · peer · "a server that is no longer paired" |
| The link between two | pairing · link ("Remove link", "Link removed", "Existing links keep working") · paired · enrolled |
| All linked computers | cluster ("Cluster" view, card title "Cluster", "Cluster address", "your cluster is complete", "Cluster CPU") |
| Being allowed to change workloads | Workload controls (Enable/Lock) · MOS write access unlocked · Read-only discovery · "control workloads" |
| The plugin's storage on a pool | Storage for tasks and migration · Log pool · "storage for this node's identity, tasks and migrations" |
| Getting ready to move | Prepare … for migration · Move profile approved · migration storage limits · placement · Check placement |
| Moving | Move · migration · transfer · evacuate · Reconcile move |
| A workload | workload · container (LXC) · project (Compose) · stack (console and docs) · kind / Type |
| Workload kinds shown raw | `lxc`, `docker`, `compose` |
