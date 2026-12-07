# OL-060 · Names and places on the MOS NodeControl page (build specification)

Status: specification for the build, 2026-12-06. Checked against the page source at release 0.9.18 (`1b0e21b`), including the **Move a workload** section (`page/src/moveplan.js`) added in 0.9.17 and 0.9.18. It replaces the original proposal; [OL-060-inventory.md](OL-060-inventory.md) records the wording before this change. The outside review (findings 1 to 11) is folded in; its decisions are listed at the end.

Design target: a desktop browser. Phone layout work is frozen (OL-053): nothing here is designed or tested for a phone, and the existing narrow layout rules stay as they are.

## What does not change

Only words and positions on the plugin page and the Dashboard card change. These keep their exact spelling and behaviour, even where they contain an old word:

- console commands and their output (`nodecontrol-ctl peers`, `control <node> status`, …), and the console words in `docs/` that quote them;
- setting names (`longPairingCode`, `discovery`, `notifyTasks`, …);
- every request the page sends: administrator action names (`pair`, `remove`, `pair-lock`, `enable`, …), control operations (`prepare-lxc`, `move`, `remove-retained`, `evacuate`, …) and their fields (`node`, `destination`, `workload`, `transaction`, …);
- API and answer fields read by the page (`node_id`, `peers`, `peer`, `introduced_by`, `kind`, …);
- the JSON download (field names `local`, `peers`, `task_node`, `migrations`, raw kinds `lxc`, `docker`, `compose`, raw operation and state words);
- error text written by the agent (`agent/`), shown as it arrives;
- internal ids in the page code and the browser's saved choices (`nodecontrol.view` = `node`, `nodecontrol.manage` = `controls`, …), so a saved choice keeps working.

None of the "old → new" rows below is a blanket substitution in code: each is applied by hand to visible text (labels, headings, hints, confirmations, results, accessible names). A row never applies to a code identifier, a string sent to or read from the agent, or the JSON report.

## Glossary

| Word | Meaning on the page | Replaces |
|---|---|---|
| **server** | One MOS computer running MOS NodeControl. "Host name" stays as the name of a system property. | node, peer |
| **this server** | The server whose MOS page is open. Where another server could be meant, the host name is used instead. | This node, local |
| **linked server** | Another server with a saved direct link to this one, whether or not it answers now. | paired node, paired server, enrolled peer, peer |
| **link** | The saved relationship between two servers. Removing a link affects those two servers only. | link, pairing (as a lasting thing) |
| **pair, pairing** | The act of asking and approving by code. A link can also arise by introduction ("added via ‹server›"). | unchanged |
| **cluster** | This server and the linked servers it reports on, including servers that do not answer now. | unchanged word, scope stated |
| **server ID** | The identifier of a server; separate from host name and key fingerprint. | Node ID |
| **key fingerprint** | The server's public key fingerprint: shortened in lists, whole in details. Not the pairing code. | Key (servers table) |
| **plugin storage** | The pool folder the plugin keeps its identity copy, tasks, history and move data in. Separate from move storage limits. | Log pool, Storage for tasks and migration |
| **workload** | An item in the workload inventory. | unchanged, scope widened |
| **workload kinds** | **LXC container**, **Docker container**, **Compose project**, by the row's raw kind `lxc`, `docker`, `compose`. "Container" or "project" alone only inside a flow already qualified (the LXC or Compose preparation form). The Compose column names the Docker Compose project, which can differ from a MOS stack label. | raw `lxc`, `docker`, `compose` |
| **workload controls** | The one permission on a server to start, stop, prepare and move its workloads. Always named with the server: "Workload controls enabled on ‹server›" / "locked on ‹server›". | MOS write access unlocked, Read-only discovery |
| **source server** | The server whose workloads the Workloads and Moves controls act on. | Node (picker) |
| **move** | Moving a workload from a source server to a destination server. | migration |
| **prepare** | Approving a workload for a move to one named destination. Not a check and not a move. | Prepare … for migration, Move profile |
| **check whether this move can run** | The dry run of a move. | Check placement |
| **resume interrupted move** | Continuing a recorded move from its last durable step. | Reconcile move |
| **permanently delete retained source data** | Deleting the archive and data left on the source after a completed move. Never shown as part of resuming. | Remove retained source data |
| **task** | A recorded action with progress on one named server. | unchanged |

## Desktop layout

### Frame

- Title, description ("One control for independent MOS servers. View this server and its linked servers."), **Copy this view** (always above every view, including setup and errors; selectable fallback kept).
- Unsupported MOS alert ("Your server identity and links are kept; …").
- **Set up this server** card, before the view tabs, only while setup is unfinished: storage not chosen (`needs_pool_setup`), or this server has more than one LAN address and none is chosen. It shows the next applicable step only (HTTPS route, then plugin storage, then address), keeps the restart and reconnect guidance, and shows its own results. Status, warnings and the agent error stay in **Manage → This server**. Once complete it disappears; the chosen address then shows as done under This server.
- View tabs: **Cluster · Server · Activity · Manage** (internal id of Server stays `node`).

### Cluster, Server, Activity

- Cluster: unchanged layout. With one server, the hint reads "Only this server so far. To add your other MOS servers, choose [Pair servers]." and the button opens Manage → Pairing.
- Server: unchanged layout. "Server ID" in the System card. Workload kinds as words. "To start, stop or move a workload, open [Workloads in Manage]." opens Manage → Workloads with this server chosen as source server when it is this server or a linked server that answers.
- Activity: unchanged layout; words only.

### Manage sections

| Section (internal id) | Contents, top to bottom |
|---|---|
| **Pairing** (`pairing`) · card "Pairing on ‹server›" | Manual pairing lock and the automatic lock with its timing, together; long-code note; **Servers on this network** (discovered servers that are not linked: not linked · waiting · wants to pair · key changed · clock · incompatible) with Pair all, Refresh servers, Scan network; Waiting for approval (code, expiry, where approval happens); Pairing requests (approve, decline, one-sided recovery); live pairing events; Pair by address. Results of these actions appear in this card. |
| **This server** (`node`) | Identity and health card (unchanged rows, "Server ID", "Plugin storage"); warnings; Connect MOS session; Enable / Lock workload controls; plugin storage choice when not chosen yet; **This server's cluster address** and Change address (restriction kept); Download cluster report (JSON) and the inventory summary. Results of these actions appear in this card. |
| **Linked servers** (`peers`) | One table built from saved links (so unreachable links stay listed), with discovery data added where a discovered row matches by key fingerprint. A discovered row in state `paired` with no saved link (registry read failed) is still listed so its link can be removed. Columns: Server (name, server ID, "added via ‹server›", Remove link), Status, Address, Plugin version, MOS version, Logical CPUs, Memory available, Pool space available, Key fingerprint (shortened), Linked since, Last seen. Registry read error shown above. Results of Remove link appear here. |
| **Workloads** (`workloads`) | Filter; **Source server** picker (this server and linked servers that answer); control state line; one block per server: heading (name, "this server", "Offline · showing last observation"), inventory notes, table with columns Server, Type, Name, Status, Compose, Actions. Start / Stop / Restart sit only on rows of the chosen live source server while its workload controls are enabled. Then **Move a workload** (Automatic, Advanced) for the chosen source server. Every action names its server. Refusals and receipts appear beside the action. |
| **Moves** (`controls`) | **Source server** picker; control state line; **Moves to resume** (interrupted rows, Resume interrupted move); **Completed moves with retained source data** (Permanently delete retained source data); Move storage limits; Enter / Leave maintenance; Evacuation (destination, Preview evacuation, Evacuate eligible workloads from ‹source› to ‹destination›). Refusals and receipts appear here. |
| **Notifications** (`alerts`) | Unchanged layout; words only. |
| **Tasks** (`tasks`) · card "Tasks on ‹server›" | **Server** picker; task list; task detail ("‹operation› · requested by ‹actor›"); history read error kept apart from an empty list; Cancel queued task and its result. |

The three source pickers are one choice (the same selected server); changing it in one section changes it in all three.

Tab counts and marks move with their content: pairing requests on Pairing, warnings and messages on This server, read errors on Linked servers, the control read error on Workloads and Moves, moves to finish on Moves, tasks under way and read errors on Tasks.

## Confirmation patterns

Every confirmation names the server it acts on; a move names both. Request fields are not changed to supply a name: names come from what the page already shows.

| Action | Confirmation text (first paragraph · second paragraph) |
|---|---|
| Start, Stop, Restart | "‹Verb› ‹workload› (‹kind›) on ‹server›?" |
| Enter / Leave maintenance | "Enter maintenance on ‹server›?" / "Leave maintenance on ‹server›?" |
| Prepare (LXC) | "Prepare ‹workload› (LXC container) on ‹source› for a move to ‹destination› [as ‹name›]?" · "The source will keep running with an ownership check installed." |
| Prepare (Compose) | "Prepare ‹workload› (Compose project) on ‹source› for a move to ‹destination›?" · "MOS will redeploy the source project and stage a stopped copy on the destination." |
| Move (Advanced) | "Move ‹workload› from ‹source› to ‹destination›?" · "The source will stop while its data is copied. The destination starts after ownership transfers." |
| Move (Automatic) | "Move ‹workload› (‹kind›) from ‹source› to ‹destination›?" · "It stops on ‹source› while its data is copied and starts on ‹destination› after the copy is checked." · budgets · "Preparation, the move check and the move run as one task on ‹source› and stop at the first refusal. The data left on ‹source› is deleted only when you choose Permanently delete retained source data in Moves." |
| Resume interrupted move | "Resume the interrupted move of ‹workload› from ‹source› to ‹destination›?" · "Resume the recorded transfer from its last durable step." |
| Permanently delete retained source data | "Permanently delete the retained source data of ‹workload› on ‹source›?" · "Verify ‹workload› and its data on ‹destination› first. This permanently deletes the retained data and archive on ‹source›. It does not resume or undo the move." |
| Increase move storage limits | "Increase the move storage limits for ‹workload› on ‹server›?" · "Approve archive and expanded limits of N MiB and N MiB on ‹server›." |
| Evacuate | "Evacuate eligible workloads from ‹source› to ‹destination›?" · existing explanation, "this destination" → ‹destination› |
| Cancel queued task | "Cancel task ‹id› on ‹server›?" |
| Enable workload controls | "Allow linked servers and administrators to control workloads on ‹server› using your current MOS session?" |
| Remove link | "Remove the link between ‹this server› and ‹linked server›?" · "Address ‹address› · key fingerprint ‹full fingerprint›" · "Other links are unaffected. ‹linked server› is asked to remove its entry too." |

Check whether this move can run, Plan the move, and Preview evacuation stay without a confirmation (they change nothing).

## Outcome and refusal patterns

| Case | Text, shown beside the action |
|---|---|
| Task accepted | "Task recorded on ‹server› · ‹id›. Its steps are in Tasks on ‹server›." |
| Task updated (no new id) | "Task updated on ‹server›." |
| Refused, or no answer, before any task was confirmed | "‹Verb› ‹workload› on ‹server›: no task was confirmed. ‹reason›" (without workload: "‹Verb› on ‹server›: no task was confirmed. …"). The reason is kept whole, including the existing note that the task is unconfirmed and how to repeat it safely; the page cannot tell a refusal from a lost answer, so it does not say "refused". |
| Recorded task that then failed | Its receipt points to Tasks on ‹server›, where the events explain the failure. |
| Control state could not be read | "Could not read workload controls on ‹server›: ‹error›" (Workloads and Moves). |
| Task history could not be read | "Could not read tasks on ‹server›: ‹error›" (kept apart from "No recorded tasks on ‹server›.") |
| Link removed at both ends | "‹this server› and ‹linked server› both removed their link." |
| Link removed here only | "‹this server› removed its link to ‹linked server›. ‹linked server› did not answer: remove its remaining entry on ‹linked server› (Manage → Linked servers) when it answers again." |

## Old text → new text

Every visible string that changes. "‹…›" is filled in from data. Strings not listed keep their wording.

### Frame, tabs, Dashboard card

| Old | New |
|---|---|
| One control for independent MOS servers. View this node and its enrolled peers. | One control for independent MOS servers. View this server and its linked servers. |
| Copy report | Copy this view |
| Report copied (N lines). Paste it where you need it. | View copied (N lines). Paste it where you need it. |
| Report text (text box label) | Text of this view |
| Copied text header "MOS NodeControl report" | unchanged (the header of the copied text, quoted in issue reports) |
| Your node identity and pairings are kept; … | Your server identity and links are kept; … |
| Tab **Node** | **Server** |
| Finish setup in NodeControl. (Dashboard) | Finish setup in MOS NodeControl. |
| Open NodeControl (Dashboard link) | Open MOS NodeControl |
| update needed (Dashboard row) | Online · update needed |

### Cluster, Server, Activity

| Old | New |
|---|---|
| Only this server so far. To add your other MOS servers, open [Manage] and choose Pair all. | Only this server so far. To add your other MOS servers, choose [Pair servers]. |
| Node ID (Server view System card) | Server ID |
| Type values lxc, docker, compose (Server view, Workloads) | LXC container, Docker container, Compose project |
| To start, stop or move a workload, open [Manage]. | To start, stop or move a workload, open [Workloads in Manage]. |
| The workload list is not available. Open Manage and choose Connect MOS session on that server. | The workload list is not available. Open Manage → This server on that server and choose Connect MOS session. |
| Move profile approved for workload ‹x› | Move preparation approved for workload ‹x› |
| added by a paired server | added by a linked server |
| A paired server (actor) | A linked server |
| Took an unsigned control message from a paired server | Took an unsigned control message from a linked server |
| Refused a control message in a paired server's name | Refused a control message in a linked server's name |
| paired servers (notification settings words) | linked servers |
| Task ‹operation› ‹workload›: ‹state› | Task ‹operation word› ‹workload›: ‹state› (operation words as in Tasks) |

### Manage frame

| Old | New |
|---|---|
| Setup and pairing · This node · Paired nodes · Workloads · Node controls · Notifications · Tasks | Pairing · This server · Linked servers · Workloads · Moves · Notifications · Tasks |
| Card title **Cluster** | **Pairing on ‹server›**; setup steps in the **Set up this server** card |

### Setup and This server

| Old | New |
|---|---|
| Choose storage for this node's identity, tasks and migrations to finish setup. | Choose plugin storage for this server's identity, tasks and moves to finish setup. |
| Storage for tasks and migration (pool list) | Plugin storage |
| Select the pool this node should use. | Select the pool this server should use for plugin storage. |
| Storage saved. The agent is restarting. Connect your MOS session again when this node shows Healthy. | Plugin storage saved. The agent is restarting. Connect your MOS session again when this server shows Healthy under Manage → This server. |
| Mount an ext4 pool in MOS, then connect again to configure task storage. | Mount an ext4 pool in MOS, then connect again to choose plugin storage. |
| Workload controls locked. / Workload controls enabled on this node. | Workload controls locked on ‹server›. / Workload controls enabled on ‹server›. |
| Cluster address · ‹address› | This server's cluster address · ‹address› |
| Cluster address (select label) | This server's cluster address |
| The address can be changed until this server is paired with another. | The address can be changed until this server is linked to another. |
| Cluster address saved. Other servers on this network appear below within a minute. | Cluster address saved. Other servers on this network appear under Manage → Pairing within a minute. |
| This node (card title) | This server |
| Node ID | Server ID |
| Log pool | Plugin storage |
| Download cluster report | Download cluster report (JSON) |
| Inventory synchronized with N of M paired nodes. | Inventory synchronized with N of M linked servers. |
| Current peer inventories: N of M. … Local inventory incomplete. | Current linked server inventories: N of M. … Inventory on this server incomplete. |

### Pairing

| Old | New |
|---|---|
| Pairing is unlocked: other servers can ask to pair. Lock it when your cluster is complete. | Pairing is unlocked on ‹server›: other servers can ask to pair. Lock it when every server you want is linked. |
| Pairing is locked: this server refuses pairing requests and automatic links. Existing links keep working. | Pairing is locked on ‹server›: it refuses pairing requests and automatic links. Existing links keep working. |
| Key (column) | Key fingerprint |
| Paired since (column) | removed from this table (now "Linked since" in Linked servers) |
| Not paired | Not linked |
| Paired (state) | row moves to Linked servers |
| Key changed: … remove its old entry under Paired nodes … | Key changed: … remove its old entry under Linked servers … |
| N new servers on this network. Choose Pair all to add them to this cluster. | N new servers on this network. Choose Pair all to link them to this server. |
| One-sided pairing: X never finished. Remove X under Paired nodes, then pair again. | One-sided pairing: X never finished. Remove X under Linked servers, then pair again. |
| Approved X. It finishes by itself in a few seconds; then it appears under Paired nodes. | Approved X. It finishes by itself in a few seconds; then it appears under Linked servers. |
| Use this when a server is not listed. Enter its LAN address as shown under Cluster address on that server. | Use this when a server is not listed. Enter its LAN address as shown under Manage → This server → This server's cluster address on that server. |

### Linked servers

| Old | New |
|---|---|
| Paired nodes (card title) | Linked servers |
| Node ID (column) | Server |
| a server that is no longer paired | a server that is no longer linked |
| Remove (servers table) / Remove link | Remove link (one place) |
| aria "Remove the link with X" | "Remove the link between ‹this server› and X" |
| Disconnect this node from ‹address›? | see confirmation patterns |
| Both nodes removed this link. / Local link removed. The peer was unreachable. … | see outcome patterns |

### Workloads and moves

| Old | New |
|---|---|
| Name, node, kind or state (filter) | Name, server, type or state |
| Local MOS inventory access is locked. | MOS inventory access is locked on ‹server›. |
| Node controls · ‹server› (card title) | Moves on ‹server›; Workloads keeps its title |
| Node (picker) / This node (option) | Source server / ‹host name› (this server) |
| MOS write access unlocked / Read-only discovery | Workload controls enabled on ‹server› / Workload controls locked on ‹server› |
| start · stop · restart (buttons) | Start · Stop · Restart, accessible name "‹Verb› ‹workload› on ‹server›" |
| ‹kind› · ‹name› (control rows) | rows merged into the inventory table |
| Move to (Advanced) | Destination |
| Prepare an LXC container for migration | Prepare an LXC container for a move |
| Prepare a Compose project for migration | Prepare a Compose project for a move |
| Its images must be available by digest on both nodes. | Its images must be available by digest on both servers. |
| Check placement | Check whether this move can run |
| Move ‹name› (Advanced) | Move ‹name› from ‹source› to ‹destination› |
| Pick the workload and the destination, read the plan, and confirm once. … Evacuating a server is in Advanced. | Pick the workload and the destination, read the plan, and confirm once. … Evacuating a server is in Moves. |
| Bind data folder, relative to this server's pool | Bind data folder, relative to ‹source›'s pool |
| Created on this server: / What ties it to this server: | Created on ‹source›: / What ties it to ‹source›: |
| Pool ‹a› on this server → ‹b› on ‹dest› (plan) | Pool ‹a› on ‹source› → ‹b› on ‹destination› |
| Tied to this server (tie heading) | Tied to the source server |
| Move ‹name› (‹kind›) to ‹dest› (plan title) | Move ‹name› (‹kind›) from ‹source› to ‹destination› |
| The move is running as one task; its steps are in Tasks. | The move is running as one task on ‹source›; its steps are in Tasks on ‹source›. |
| ‹name› · ‹phase› · ‹destination› (move rows) | ‹name› · ‹phase› · to ‹destination› |
| Reconcile move | Resume interrupted move |
| Remove retained source data | Permanently delete retained source data |
| Migration storage limits | Move storage limits |
| Increase this node's limits for a prepared workload. A move uses the limits approved on both nodes. | Increase the limits on ‹server› for a prepared workload. A move uses the limits approved on both servers. |
| ‹name› (‹kind›) (limits list) | ‹name› (‹kind word›) |
| Evacuate eligible workloads | Evacuate eligible workloads from ‹source› to ‹destination› |
| Task recorded · ‹id› / Task updated / error | see outcome patterns |

### Notifications and Tasks

| Old | New |
|---|---|
| Tell me when a paired server stops answering or answers again | Tell me when a linked server stops answering or answers again |
| … this server asks each paired server once a minute … | … this server asks each linked server once a minute … |
| A task is a start, stop, restart or move of a workload. | Tasks include preparing, starting, stopping, restarting and moving a workload. |
| Watching N paired servers. / No paired server to watch yet. | Watching N linked servers. / No linked server to watch yet. |
| Task history for selected node | Tasks on ‹server› |
| No recorded tasks. | No recorded tasks on ‹server›. |
| Operation words shown raw | Plan move, Automatic move, Prepare LXC container, Prepare Compose project, Check move, Move, Preview evacuation, Evacuate, Permanent deletion of retained source data, Increase move storage limits, Start, Stop, Restart, Enter maintenance, Leave maintenance, Cancel task; unknown words shown raw |
| State words shown raw | Queued, Running, Succeeded, Failed, Cancelled, Interrupted; unknown words shown raw |
| ‹operation› · ‹actor id› (detail) | ‹operation word› · requested by ‹server name, Console or Administrator› |

## Outside review decisions

| Finding | Decision |
|---|---|
| 1 · command target | Taken. Source server picker in Workloads; actions only on the chosen live server's rows; the Server view's shortcut lands on Workloads with that server chosen; confirmations name source and destination. |
| 2 · removal scope | Taken. One Remove link, in Linked servers, both ends named, address and full fingerprint shown, partial completion explained. List built from saved links. |
| 3 · cleanup | Taken. Moves to resume and Completed moves with retained source data are separate lists; deletion worded as permanent and names the destination to verify. |
| 4 · refusal | Taken. Refusals and receipts shown beside the originating action; Tasks has its own server picker; read errors kept apart from empty lists. |
| 5 · workload kinds | Taken. Three kinds as words; Compose column unchanged. |
| 6 · setup | Taken. Set up this server card with the next applicable step; HTTPS route and restart guidance kept; post-save text points to Pairing. |
| 7 · preparation | Taken. Prepare, Check whether this move can run, and Move keep separate labels; Activity says "Move preparation approved". |
| 8 · offline | Taken. Words unchanged where they already say "last reported" and "last seen"; no cause is claimed. |
| 9 · locks | Taken. "Pairing on ‹server›", lock text names the server, workload controls named with the server. |
| 10 · reporting | Taken. Copy this view stays global and copies what is displayed (kind words); the JSON keeps raw kinds; Download is labelled (JSON). |
| 11 · Dashboard and supporting states | Taken for desktop. Full product name on the link; "Online · update needed"; loading and error states unchanged. Phone-specific points dropped (OL-053). |

Phone-specific design and verification from the review are dropped under OL-053. Existing narrow layouts stay in place.
