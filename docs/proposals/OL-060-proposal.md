# OL-060 proposal: one word for each thing, one place for each task

Written 2026-12-06 by the build agent for the maintainer, from [OL-060-inventory.md](OL-060-inventory.md). **Nothing is built.** An outside agent reviews this adversarially, then the maintainer decides; the change itself is a later run. New text written before then (the move screens of OL-059) already uses the recommended words in section 1, so it will not need a second rename.

## 1. Glossary

One word for each thing. "Replaces" lists the words it takes over on the page and the Dashboard card. Console commands, setting names and API fields keep their names (section 3).

| Use | For | Replaces | Why |
|---|---|---|---|
| **server** | one MOS computer running MOS NodeControl | node, peer, host (as a word for the computer) | Operators already call their MOS boxes servers; MOS itself does; the Cluster view, Activity and Notifications already say server. "Node" is a cluster-software word with no meaning in MOS. |
| **this server** | the server whose MOS page is open | This node, local | Already used on cards and in Notifications. |
| **linked server** | another server this one is paired with | paired node, paired server, enrolled peer, peer | One word for the state after pairing. "Linked" matches what already says "link" (Remove link, Link removed, Existing links keep working). |
| **pair** (verb), **pairing** (the act) | asking for and approving a link, with the code | — (kept) | Pair all, Pairing requests, Pairing is locked stay. Only the act is called pairing; the result is a link. |
| **link** | the lasting connection between two servers | pairing (as a state), enrollment | "Remove link" already exists; "Paired since" becomes "Linked since". |
| **cluster** | all servers that are linked with this one, directly or through others | — (kept) | Cluster view, Cluster address stay. |
| **server ID** | the identity a server keeps across updates | Node ID | Same thing; follows "server". |
| **key** | the server's public key, shown shortened | Key fingerprint (kept in full only in the This server details) | The servers table already says Key. |
| **workload** | an LXC container or a Compose project that MOS NodeControl can control or move | — (kept) | Already the general word. |
| **container** / **Compose project** | the two kinds of workload, in sentences | stack (on the page), "Type" column values `lxc`, `compose` | Show "LXC container" and "Compose project" instead of the raw kind words; "stack" stays a console and documentation word. |
| **workload controls** | the per-server switch that lets administrators and linked servers start, stop and move workloads | MOS write access unlocked, Read-only discovery | Already the button name (Enable / Lock workload controls); the state line should use the same words: "Workload controls on" / "off". |
| **move** | stopping a workload on one server and starting it on another, with its data | migration, transfer, migrate | Move is already the button; "migration storage limits" becomes "move storage limits", "Prepare … for migration" becomes "Prepare … for a move". |
| **prepare** | the one-time setup on both servers before a workload can move | placement, profile (on the page) | "Move profile approved" becomes "Prepared for moving"; "Check placement" becomes "Check move". |
| **evacuate** | move every eligible workload off this server | — (kept) | Distinct action, distinct word. |
| **plugin storage** | the pool folder where MOS NodeControl keeps its identity, tasks, logs and moves | Storage for tasks and migration, Log pool | One name; the row in This server reads "Plugin storage: <pool>, mounted". |
| **task** | a recorded action with progress | — (kept) | Already used. |

Words that go: **node** (all three meanings), **peer**, **enrolled**, **paired** as an adjective (kept only as the verb), **migration**, **placement**.

### Where "node" stood for three things

1. *This computer* (This node, Node controls · <name>, storage for this node's identity) → **this server**.
2. *Another linked computer* (Paired nodes, "Disconnect this node from …", "Both nodes removed this link") → **linked server**.
3. *Any server, chosen in a list* (Node view, the Node picker in Node controls, Filter "node") → **server** ("Server view", "Server" picker).

## 2. Layout map

### What a new operator sees first

Today a new server opens on Manage → Setup and pairing (correct: setup happens there) but the card is titled "Cluster", and after setup the page jumps to the Cluster view with one card and the hint to go back to Manage. Proposed:

1. **Before setup:** a single **Set up this server** screen in place of the tabs: storage, MOS session, cluster address, in that order, one step at a time. The view tabs appear once setup is done.
2. **After setup, alone:** Cluster view with one card and a **Pair servers** button (instead of the text hint) that opens the pairing section.
3. **After pairing:** Cluster view as today.

### Views (top tabs)

| Today | Proposed | Change |
|---|---|---|
| Cluster | **Cluster** | none |
| Node | **Server** | renamed (n → s) |
| Activity | **Activity** | none |
| Manage | **Manage** | sections reordered and renamed, below |

### Manage sections

| Today | Proposed | Holds | What moves |
|---|---|---|---|
| Setup and pairing (card "Cluster") | **Pairing** | servers on this network, pair / approve / decline, waiting requests, pair by address, pairing lock, automatic lock | storage, MOS session and cluster address move to **This server** (or to the setup screen before setup) |
| This node | **This server** | identity, versions, resources, plugin storage, cluster address (change it), MOS session, workload controls on/off, warnings, Download cluster report | gains setup items from today's first card |
| Paired nodes | **Linked servers** | one row per linked server with its state, Remove link | merged with the servers table's paired rows: today a linked server shows in two places with two Remove buttons |
| Workloads | **Workloads** | every server's workloads, with start/stop/restart per row, and **Move a workload** (OL-059, automatic and advanced) | start/stop/restart and moving move here from Node controls, next to the list they act on |
| Node controls | **Moves** | moves in flight (Reconcile move, Remove retained source data), move storage limits, maintenance, evacuation | renamed; only what is about moves and the server's maintenance stays |
| Notifications | **Notifications** | as today | none |
| Tasks | **Tasks** | as today, title "Tasks on <server>"; operation words shown as sentences ("Move", "Prepare container") | title loses "for selected node" |

The server picker of Node controls ("Node: This node / …") becomes a **Server** picker at the top of Workloads and Moves, so it is clear which server's controls are in use.

## 3. What does not change

- **Console:** every `nodecontrol-ctl` command and argument (`status`, `peers`, `discovered`, `pairing`, `workloads`, `tasks`, `metrics local|cluster|node`, `activity`, `alerts`, `version`, `control <node> <operation> …`), and the console's output fields.
- **Setting names** in the plugin settings file: `discovery`, `acceptIntroductions`, `longPairingCode`, `notifyTasks`, `historySaveMinutes`, `saveHistory`, `metricsExportFile` and the rest of `docs/SETTINGS.md`.
- **API and file fields:** `node_id`, `peers`, `paired`, the task operation names (`prepare-lxc`, `move`, …), activity kinds and actor words (`peer`), the registry and state files. The page translates them to the glossary words when it shows them.
- **Every action, check and refusal:** the overhaul changes words and layout only. No button gains or loses an effect, no confirmation is removed, nothing that is refused today is allowed, and nothing allowed today is refused. Refusal texts that come from the agent keep their meaning; where they use "node", their wording is changed in the same run only if the console output is unaffected.
- **Copy report:** keeps its format; the view and section names in it follow the new names.

## 4. Open choices for the maintainer

| # | Choice | Options | Recommendation |
|---|---|---|---|
| 1 | Word for one MOS computer | server · node · host | **server** (section 1). |
| 2 | Word for another linked computer | linked server · paired server · peer | **linked server**: "paired server" keeps "paired" in two meanings (the act and the state). |
| 3 | Rename the console's `node` words too (`metrics node ID`, `control <node>`) | yes, with the old words kept as aliases · no | **No** in this run. Console words are used in scripts and docs; renaming them is a separate decision with its own compatibility rule. |
| 4 | A separate setup screen before the tabs | yes · keep setup inside Manage | **Yes**: setup is three steps that happen once; inside a section of Manage it is easy to miss one. |
| 5 | Move start/stop/restart and Move a workload into **Workloads** | yes · keep them in Node controls | **Yes**: the action sits next to the list it acts on, and the picker of servers is needed there anyway. |
| 6 | Merge Paired nodes into the servers table | merge into **Linked servers** · keep both | **Merge**: a linked server is in two tables with two Remove buttons today. Keep "Servers on this network" in Pairing for servers not yet linked. |
| 7 | Show workload kinds as words | "LXC container" / "Compose project" · keep `lxc` / `compose` | **Words**, with the raw kind in Copy report for support. |
| 8 | Keep "Activity" as the name of the timeline | Activity · History · Log | **Activity**: it is already in the docs and the changelog. |
