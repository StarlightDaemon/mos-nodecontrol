# Decisions

Durable design decisions, newest last. A decision that needs the maintainer's call is marked **pending** and also listed in `docs/OPEN-LOOPS.md`.

## D-001 Name

Display name **MOS NodeControl**. "MOS Federation" was the old working name and is retired. Repository, Go module and Debian package are named `mos-nodecontrol`.

**Plugin id: `nodecontrol`** (no spaces). This is the `name` in `page/plugin.config.js` and so MOS's folder name for the plugin (`/boot/optional/plugins/nodecontrol/`, `/var/www/mos-plugins/nodecontrol/`). *Amended 2026-11-30 on the maintainer's decision (OL-005).* The first scaffold used `mos-nodecontrol`. MOS derives a second name from the repository (its name minus a leading `mos-`) for its "already installed?" check, so with the repository called `mos-nodecontrol` the two names only agree if the plugin id is `nodecontrol`; otherwise installing a different tag over an existing install leaves the old version folder behind (`docs/mos-platform-notes.md`, "Plugin name"). `tests/pluginconfig_test.sh` fails if the two ever differ. The Debian package name is a separate thing and stays `mos-nodecontrol`: MOS only reads it from the `.deb` to purge it, it matches the repository and release file names, and it cannot be mistaken for another package.

The repository name is also fixed by this rule: if it were renamed, the plugin id would have to follow. The project is an unofficial community plugin and says so. Whether and how to raise the use of "MOS" in the name with the MOS developers is **pending** (OL-009).

## D-002 Licence and no copied MOS code

MIT, "Copyright (c) 2026 StarlightDaemon". **No MOS source code is copied into this repository.** MOS's API and frontend are AGPL-3.0; its other repositories and the reference plugin are GPL-3.0 (`docs/mos-platform-notes.md`, licence table). Reading MOS source to learn its interfaces is fine; the repository cites file, line and commit instead. `page/vite.config.js` was written after reading the reference plugin's build and has the same overall shape; see OL-010.

## D-003 Version scheme: plain `X.Y.Z`

`VERSION` holds one plain `X.Y.Z` (starting `0.0.1`) and is the single source of truth. Git tags and GitHub releases use the same string with no `v` prefix and no `-dev.N` suffix.

Why: MOS names the installed version folder after the release tag, and the boot script only starts versions whose folder matches `^[0-9]+\.[0-9]+\.[0-9]+$`. Any other tag installs but silently does not come back after a reboot. MOS also treats GitHub's first-listed release as "latest", pre-releases included, so pre-releases are not published. Evidence: `docs/mos-platform-notes.md`, "Answers to the scaffold handoff's unknowns", item 2.

`page/plugin.config.js` must carry the same version as a literal (MOS reads it with a regular expression). `make check-version` fails if they differ, and `packaging/build-release.sh` refuses any other version shape.

## D-004 Packaging: `dpkg-deb`, not nfpm

The `.deb` is built with `dpkg-deb` from a staged tree by `packaging/build-release.sh`.

Why: it is already on the development machine and on GitHub's Ubuntu runners, so the build downloads nothing; the package is tiny and fixed (two binaries, the page, one `prerm`); and it matches how the reference plugin builds its package. Output is reproducible: timestamps come from the commit (`SOURCE_DATE_EPOCH`), and `--root-owner-group`, `-trimpath` and sorted tar make it deterministic. Revisit if the package needs generated maintainer scripts, several architectures per run, or signing.

The file is named `mos-nodecontrol_<X.Y.Z>_<arch>.deb`. MOS picks the `.deb` by the architecture in its last name segment, and allows exactly one per architecture. `Version` in the control file is plain `X.Y.Z`.

## D-005 Repository layout: deviations from the proposal

The scaffold handoff proposed a layout. Reading the installer changed these parts:

| Proposed | Chosen | Why |
|---|---|---|
| `plugin/functions`, `plugin/settings.json` | `functions` and `settings.json` at the repository root | MOS reads both from the source tarball's root (`plugins.service.js` L893 to L920). |
| a MOS "release tarball" of built parts | `.deb` plus `.md5` are the release assets; `dist/mos-nodecontrol-<X.Y.Z>-release.tar.gz` is a side-loadable copy of the plugin folder as MOS keeps it | MOS has no release tarball; it uses the `.deb` asset and GitHub's source archive. The tarball is for side-loading and inspection (OL-001). |
| built page in `staticfiles/` | built page inside the `.deb`, under `/var/www/mos-plugins/nodecontrol/` | Nothing in the installer places built page files; the reference plugin ships them in the `.deb`. |
| `go.mod` in `agent/` with module path `github.com/StarlightDaemon/mos-nodecontrol` | as proposed | The decided path is used verbatim. Because the module sits in a sub-directory it is not importable as a library from that path; it is an application, so this does not matter. |
| `agent/internal/...` as listed | added `internal/mos` (reads the MOS release file and mount points), `internal/agent` (run loop) and `internal/testutil` | Keeps `config` to configuration and makes the run loop testable. |
| `tests/` for shell tests | also holds the metadata, hygiene and package checks | `make test` runs them. |

The agent is installed at `/usr/bin/nodecontrold` and the CLI at `/usr/bin/plugins/nodecontrol-ctl`. Only the CLI goes into `/usr/bin/plugins`, because MOS lets the page run anything in that folder.

## D-006 Default state location: `/boot/optional/mos-nodecontrol`

The node identity (UUID and ed25519 key) is kept in a configurable state directory. The default is `/boot/optional/mos-nodecontrol`, a sibling of MOS's `plugins/` folder.

Why not the plugin's own folder (the handoff's interim default): MOS deletes `/boot/optional/plugins/<name>/` entirely on uninstall, after running `dpkg --purge` (`plugins.service.js` L1541 to L1547). That would break the rule that uninstall keeps the identity. Why not `/boot/config`: MOS owns it, and the agent refuses any state directory inside it. Why not a pool by default: a pool may not be mounted when the agent starts, and its name is a per-node choice. The agent also refuses to create state under `/mnt/<pool>` until that pool is a real mount point, so it cannot write into the RAM-backed root by mistake.

**Open:** whether MOS or the boot disk's filesystem treats other `/boot/optional` entries specially, and whether the boot disk can enforce mode 0600 on the private key (it may be FAT), are not known. The agent reports a warning in its health output when the key's mode cannot be enforced (OL-002). A later milestone may move the key to a pool or encrypt it.

## D-007 Agent lifecycle

- `mos_start` launches `nodecontrold` with `start-stop-daemon --start --background --make-pidfile` and `/dev/null` for all three standard streams, then returns immediately. It is idempotent.
- The agent also redirects its own descriptors 0 to 2 to `/dev/null` at start and holds an exclusive `flock` on `/run/mos-nodecontrol/nodecontrold.lock`, so a second copy exits quietly (exit status 0) however it was started.
- Not an `/etc/init.d` script: it lives in RAM and is reinstalled with the `.deb` at each boot, so it would add a second, unproven start path.
- The agent never needs the network in 0.0.1. It opens its health socket first and establishes the identity in the background, retrying with backoff while a pool is not mounted. A corrupt identity is reported and not retried or regenerated.

## D-008 Health over a Unix socket only

`GET /health` is served on `/run/mos-nodecontrol/agent.sock` (mode 0600, directory 0700). There is no TCP listener in 0.0.1. The page reaches it through MOS's plugin query API by running `nodecontrol-ctl status`. Because MOS discards a failing command's stdout, `status` exits 0 and prints `"status": "stopped"` when the agent is not reachable; `--strict` gives a non-zero exit for scripts.

## D-009 Version gate repeated in every hook

MOS ignores a failing `pre_install`. `functions` therefore checks that MOS is a supported version (0.6.3-stable or 0.6.4-stable since 0.9.14) in `pre_install`, `install`, `mos_start` and `plugin_update`, and starts nothing otherwise. `mos_osupdate` only reports. Nothing ever releases anything the agent protects, which keeps room for the later fencing milestone.

## D-010 `uninstall` keeps state

`uninstall` stops the agent and nothing else. The identity and state stay. Later milestones depend on this.

## D-011 Agent runs as root in 0.0.1

The simplest option: MOS runs the boot script and the hooks as root, so the agent runs as root too, and its health socket is mode 0600. Privilege separation is planned for later. **Pending** the maintainer's confirmation (OL-007).

## D-012 Settings hold non-secret values only

`settings.json` (`stateDir`, `logPool`) is exposed by MOS's settings API and copied under the web root with the page. It never holds keys, tokens or pairing secrets. MOS does not copy `settings.json` on update, so every key is optional with a default.

## D-013 Git identity

Commits carry the maintainer's identity only, with no agent trailers. In this repository the identity is set to `StarlightDaemon <StarlightDaemon@users.noreply.github.com>`, a placeholder that avoids putting a personal address in a public history. **Pending:** the maintainer confirms the name and address to use before the repository is published. History can still be rewritten until a remote exists (OL-008).

## D-014 Not in 0.0.1

Pairing and mutual TLS, migration logic, SQLite, Docker and VM support, high-availability behaviour, a TCP listener and any change to MOS's own configuration are all out of scope for this version. `docs/DESIGN.md` says where each later milestone plugs in.

## D-015 Milestone order and local transport tests

The release roadmap places remote lifecycle before artifacts, then fencing before either migration adapter. This supersedes the preliminary research milestone numbers. Local transport tests use Unix sockets or in-memory connections to honor the development host's port restriction. Real LAN, MOS authorization and boot behavior require independent MOS evidence.

## D-016 Discovery enrollment

Bootstrap through the local administrator console. Each operator issues a ten-minute, signed invitation for the other node’s fingerprint and approves the reciprocal invitation against an independently authenticated pin. This avoids an unauthenticated network bootstrap listener. Each signed message includes a fresh random nonce and one explicit LAN endpoint. The receiver remembers its digest until expiration. Trust changes are serialized and fsynced. Standard TLS leaf certificates rotate automatically under the pinned Ed25519 key. Changing the long-lived identity requires a fresh enrollment. The page can read resource summaries. Authority to modify workloads remains deferred pending MOS read-only discovery and role verification.

### Private 0.0.2 rough-test package

The operator requested the planned capability set in one build before VM acceptance. Use the next plain development version, 0.0.2, for testing. Keep 1.0.0 gated on the published acceptance criteria. Use local destination templates and explicit admission on both sides. MOS Compose source fencing must survive recreation of its working YAML from boot. A mandatory permission bind and removal of the source containers accomplish this without deleting a MOS stack or relying on its delete-volume behavior. WebUI writes require a console-approved transient browser key because the MOS query binary receives arguments without a verifiable individual operator identity.

## D-017 LAN discovery and pairing with a code (0.9.9)

Servers find each other with signed multicast announcements and pair agent to agent; an administrator approves on the receiving server after comparing a six-digit code. Introductions let one pairing join a whole group. The protocol as built is in `docs/PAIRING.md`. The handoff's design was followed except where listed here, each for a concrete defect.

1. **Commit and reveal added to the code exchange.** As specified, the code was a hash of both keys and one random value from each side, sent in plain. An attacker relaying between the two servers and answering last could try random values until both sides showed the same six digits (a million tries, well under a second). The requester now sends a hash of its value first and reveals the value only after the receiver has fixed its own (`commitment`, `POST /v1/pair/reveal/{id}`). Neither side can then steer the code.
2. **Host names are restricted to host-name characters**, not "64 printable characters". The name is shown on another administrator's page and in notifications; letters, digits, dot, hyphen and underscore leave nothing to disguise.
3. **A refused introduction is taken back.** If one of the two introduced servers refuses, the introducer tells the other (`declined`), which removes the peer it had just accepted from that introducer. Without this, one side would list a peer that does not list it. Unreachable servers are retried every 30 seconds for 10 minutes.
4. **"Incompatible" means a different major version.** The handoff left the rule open.
5. **Hygiene scanner allows `10.0.0.x`.** The scanner refused every private address, but the handoff requires `10.0.0.0/24` in examples and tests. Only that /24 is exempt; other private addresses needed by tests are built from bytes.
6. **`NODECONTROL_LAN=off` and injected network hooks.** The listener now starts on every configured node, so an agent started by a test would open a port on the development machine. The variable turns the listener, discovery and automatic address off together, and `agent.Options` lets tests supply an in-memory network. `make test` exports it.
7. **An unpaired server re-selects its address** when the saved one is no longer assigned to it. Otherwise a moved or re-addressed fresh server would announce nothing and need a manual choice.
8. **Listener connection cap (128)** and discarded TLS error log, because unenrolled hosts can now complete a handshake.
9. **One waiting request per requesting key;** a new one replaces the old. Commitments are remembered until they could no longer be valid, so a captured request cannot be replayed.
10. **Refresh is not administrator-gated.** It sends one multicast query, rate-limited, and returns what the read-only list already shows, through `nodecontrol-ctl discovered refresh`. The page loads the list and the address choices without a MOS session; Pair, Approve, Decline, Cancel and Scan network need one.
11. **Console command `nodecontrold pair`** added so a server whose page is unavailable can still be paired by root.
12. **Discovery cache full:** new servers are ignored until an entry expires, rather than evicting a listed one, so a flood cannot push real servers off the list.
13. **Introductions reach only the direct peers of the two servers that paired.** Joining two existing groups therefore links each group with one server of the other; documented as a limit rather than adding multi-hop introductions.
14. **Registry version 2** adds `introduced_by` and `added`. Version 1 is read and upgraded; 0.9.8 cannot read version 2.

## D-018 Pair all: one request per server, one code per server (0.9.10)

The maintainer asked for one action that reaches every server on the LAN, approved with a code on each, and reusable when a server is added or replaced.

- **Pair all sends ordinary pairing requests, one per unpaired server, in parallel.** It is not a multicast request. The commit-and-reveal exchange of D-017 needs a conversation with each receiver, and all tested limits and outcomes apply unchanged.
- **Each server has its own code.** A single code for the batch would have to come from the requester alone. An attacker posing as one receiver would learn it and could present it, with its own key, to the others. The page lists the code next to each server instead.
- **The same action is the "rebroadcast".** It asks only servers that are not paired, so on a cluster member it reaches just the new server, and introductions link it to the rest.
- **A waiting request closes when the two servers become linked another way** (status answer `linked`). Without this, Pair all from a new server left requests on every member after the first approval.
- **Outgoing requests may number 32** (the peer limit) instead of 8. The receiving side's limits are unchanged.
- **Removal still does not spread.** Replacing a server means removing its old link on each remaining server. A spreading removal would let one compromised member isolate the others.
- **Not built, on purpose:** the pairing lock and the other hardening items listed in `docs/SECURITY.md`. They change what the operator sees and none can be checked on real servers yet.

## D-019 Pairing lock (0.9.11)

- **Per server, set by its administrator, off by default.** A new server must be able to pair, and the lock is only meaningful as that server's own decision. There is no cluster-wide lock command: it would be one more thing a compromised member could trigger or undo on others.
- **A marker file, failing closed.** `pairing.lock` in the state directory; if it cannot be examined the server is locked. It is separate from `pairing.json` so that a damaged requests file cannot unlock a server.
- **Locked means no pairing in either direction:** requests and introductions are refused, and the server starts none. Requests it had already approved may finish; everything else waiting is closed on both sides with a message.
- **The server stays visible.** It keeps announcing and answering hello, so another server's operator gets "pairing is locked there" instead of a silent failure. Hiding it would add little: the listener is still reachable by a scan.
- **Not automatic.** Locking itself some time after the last pairing was considered and left for the maintainer (OL-030): it would surprise an operator who adds a server later.

## D-020 Cluster dashboard: a Dashboard card and three views, no sidebar entry (0.9.12)

The maintainer asked for NodeControl in the MOS menu beneath Dashboard and Disks.

- **Not possible from a plugin without altering the host page, and the plugin never does that.** The MOS sidebar is a fixed list (`docs/mos-platform-notes.md`). Injecting an entry into the host's DOM or router would break on any MOS update and makes the plugin responsible for faults in MOS's own navigation.
- **Instead: a card on MOS's Dashboard** (the supported `widget` mechanism) **and the plugin page split into Cluster, Node and Manage.** The card is the at-a-glance entry point; **Plugins → MOS NodeControl** stays the other.
- **Manage is the old page, moved.** Its markup, actions and tests are unchanged apart from the wrapper, so none of the pairing or workload behaviour needed re-proving. The old "Cluster resources" strip is removed because the Cluster view replaces it.
- **View state stays inside the component** (and `localStorage`). The host's URL and router are not touched. The card links with a plain `href="/plugins/nodecontrol"`.
- **The card must never break the Dashboard:** it catches its own errors, shows a short message instead, and stops polling when removed.
- **Upstream:** a real sidebar entry needs a change in MOS. No issue or pull request is opened without the maintainer (OL-033).

## D-021 Metrics: sampled from /proc, kept in memory, fetched from peers only on demand (0.9.12)

- **The agent samples `/proc` and `/sys` itself.** No MOS API call (it would need a credential and couple the agent to MOS's response shapes), no external commands, no new dependency. The root is injectable, so tests run against a fixture tree.
- **Two rings in RAM: 360 points at 10 s and 1440 at 1 min.** Rule 7 and the efficiency section forbid routine writes to the boot disk; a pool may be absent. Losing history on restart is accepted for 0.9.x and stated on the page (OL-036).
- **Files stay open and are re-read in place**, so a sample allocates nothing. Measured 54 µs per sample and 0.0029 % of one core over 10 minutes (`docs/CLUSTER-DASHBOARD.md`).
- **Peers are asked only when a local page or card asks.** No background polling between servers: an idle cluster costs nothing on the network. The price is that a peer's history as seen here is whatever the peer itself holds, which is why history is served by each owner and not collected centrally.
- **One enrolled-only, read-only route on the existing listener** (`GET /v1/metrics`). `/v1/node` is unchanged, so mixed versions keep working; a `404` marks an older peer, which falls back to its `/v1/node` figures.
- **A fixed, reviewed field list.** No addresses, interface names, paths, serial numbers or process data leave a server; a test scans for them. Everything received from a peer is bounded and cleaned before use, because a paired server may be compromised.
- **Same gate as the existing read-only queries.** `nodecontrol-ctl metrics` needs no administrator session, like `status` and `peers`. Whether MOS limits the query API to administrators is unmeasured; that is recorded as a finding (OL-035) and not changed silently for one command.

## D-022 Charts: own SVG component, no chart library (0.9.12)

- **`page/src/LineChart.vue` draws lines, a grid, a hover cursor and a legend in plain SVG.** The need is small (a few lines, at most 1440 points each), a library would multiply the size of the bundle the MOS WebUI loads, and no new npm dependency keeps the offline build and the licence notices unchanged.
- **Colours are a fixed eight-colour set chosen for colour-blind readers**, assigned in order of appearance and kept for the life of the page; names appear in the legend, tooltip and cards, so colour is never the only cue. Surfaces and text use the host's Vuetify theme variables for light and dark.
- **The Dashboard card is a second federated module** sharing one small helper module with the page. It asks for current values only.

## D-023 Cluster dashboard: differences from the written plan (0.9.12)

Made during the build; each keeps the plan's intent.

1. **`epoch` parameter on `/v1/metrics`.** A sequence number alone cannot tell a restarted agent from a continuing one. The agent's run ID travels with the cursor; a mismatch returns the whole ring marked `full`.
2. **History as columns** (one array per metric) instead of one object per point: about a third of the size, and absent readings are `null`.
3. **"Physical interface" means it has a `/sys/class/net/<name>/device` link**, minus the internal bridges and container interfaces already excluded when choosing the cluster address. A name list would miss vendor naming schemes.
4. **Pools are filesystems mounted one level under `/mnt/`**, skipping tmpfs, overlay and network filesystems, plus the selected pool. Read from the mount table once a minute, not from the MOS API.
5. **Peer answers are reused for 2 seconds and a failed peer is not retried for 15 seconds**, so two open pages and a Dashboard card do not multiply requests, and a dead peer does not cost 3 seconds on every refresh.
6. **Hardware facts are sent to the page with every answer.** They are small, and the alternative (a second request and a cache in the page) added more code than it saved.
7. **The first sample is taken 1 second after start**, so a freshly started agent shows CPU use at once instead of after 10 seconds.

## D-024 No controller node; healing in layers; three voters for automatic failover

Decided with the maintainer on 2026-12-05. This records what NodeControl is and is not, so the question is not reopened by accident.

**1. There is no controller or orchestrator node, and none will be required.** Every server stays a complete, independently administered MOS server. A required central machine would be the one thing every other server depends on, which breaks the promise in `docs/DESIGN.md` that an unreachable server never blocks another. It would also hold power over every server, and the design deliberately avoids shared administrator tokens and a central certificate authority. The cluster dashboard and migrations already work server to server, and any server can show the cluster view.

**2. "Healing" is built in layers. Only the first is in scope today.**

| Layer | What it does | Status |
|---|---|---|
| 1. Awareness | Any two or more servers can see that another is missing, with its last-seen time. Membership corrects itself, for example enrolled peers passing on a changed address (OL-026). | Mostly built (pairing, cluster dashboard). |
| 2. Operator-approved recovery | A person starts a cold migration or recovery from a surviving server. | Planned (ROADMAP, ARCHITECTURE). |
| 3. Automatic failover | Surviving servers decide a server is gone and restart its workloads elsewhere. | **Not planned.** Long-horizon; needs MOS support not yet verified. |

**3. Automatic failover needs a majority of voters, so at least three.** With two voters, the survivor cannot tell a crashed server from a cut cable. If it restarts the other's workloads and that server is still running them, two copies write the same data (split brain). A majority needs three voters. Failures tolerated: 3 voters survive 1 loss, 4 survive 1, 5 survive 2, 7 survive 3. An even count adds cost without tolerating more failures. Automatic failover also needs (a) fencing, forcibly stopping a lost server so it cannot return and interfere, and (b) the workload's data present on the surviving server through replication or shared storage. Proxmox solves the first with Corosync votes and watchdog fencing; NodeControl has neither.

**4. What this means by cluster size.**
- **1 server:** NodeControl has little to offer; not a target.
- **2 servers:** federation, awareness, dashboard and operator-approved migration all work. No automatic failover. An optional witness (section 5) can make two servers a three-voter group.
- **3 or more servers:** meets the voter minimum, if automatic failover is ever built.

**5. Optional witness (later, not required).** A small always-on machine, such as a Raspberry Pi, could join as an ordinary peer or as a vote-only member, like a Proxmox QDevice. It would supply the third vote for a two-server group and be a stable place to open the cluster dashboard. It gets no extra authority, and servers keep working without it. Open design question: whether it runs the full plugin (a MOS node) or a smaller vote-only agent. Not scheduled.

**Not decided here:** whether MOS exposes what automatic failover needs (workload start and stop hooks, fencing, storage replication). That must be checked in MOS before layer 3 is considered. It is not a reason to rewrite MOS.

## D-025 CPU steal: shown on its own, still part of "busy"

Decided during the 2026-12-05 long run (OL-039).

- **"Busy" keeps including steal time.** Steal is time a virtual machine wanted to run but its host gave to something else. Taking it out of "busy" would change what every existing chart, the 24-hour `cpu_max` column and older paired servers mean, and a server that is being starved by its host would look idle. From inside the machine, that time was not available for work, which is what "busy" is for.
- **Steal is also reported separately:** `cpu_steal` in the current values of `/v1/metrics` (percent of the last 10 seconds, whole machine). It is left out when zero, so physical servers and older pages see no change, and it is bounded like every other value from a paired server. It is not in the history rings: one more column in two rings on every server for a number that is zero on real hardware was not worth it.
- **The Node view shows it only when above zero**, worded as "Taken by the host (steal)".

## D-026 Privilege separation: a root main process and an unprivileged network process

Decided during the 2026-12-05 long run (OL-029, OL-007). Default chosen 2026-12-05 by Heath; revisit after lab results. Full description: `docs/PRIVSEP.md`.

- **Two processes of one binary.** `nodecontrold` stays root and keeps the key, the state, the workloads and the local socket. `nodecontrold network` does everything that touches the LAN. They talk over two socket pairs created before the second process starts (no socket file), with ordinary HTTP and JSON on connections passed as descriptors, so both sides use the standard library's parsers. No new dependency.
- **A fixed numeric user, 60931, with no account.** MOS rebuilds its root filesystem at every boot and reinstalls the package, so an account made by the package would be re-created each boot and could change its number. A number needs nothing outside the package. `nobody` is shared with other software, and processes of one user can signal and inspect each other. `"privsepUser"` changes the number. *Revisit* if MOS turns out to reserve or use that number.
- **The private key stays in the root process; the network process signs through the helper.** The helper builds the 24-hour certificate itself and signs only TLS 1.3 handshake input and discovery or pairing messages. Handing the loaded key over at start would be simpler and save one local request per handshake, but a takeover would then yield the node's identity for good.
- **No ownership change on disk.** State files keep owner, mode and format; the network process works from read-only copies in RAM. An update from 0.9.14 therefore migrates nothing, and a downgrade reads the same files.
- **The pairing lock is enforced by the root process.** The marker stays in the state directory; the root process refuses to add a server while it exists, whatever the network process asks.
- **`no_new_privs` by a second start.** Go's standard library cannot set the flag when it starts a process, and the flag is per thread. The network process sets it on one thread and starts itself again from that thread; the second start checks it for the whole process and refuses to run without it.
- **`"privsep": false`** runs one root process as before. It is a diagnosis switch for the lab, shown as a warning in the status. *Revisit:* remove it once two-process operation is accepted on real servers.
- **Tests keep the single-process path by default.** `agent.Run` splits only when its options say so; the installed entry point says so unless the setting is off. Every earlier test runs unchanged, and the federation code is the same in both arrangements (it reaches the key, the registry and the sampler through the seams in `agent/internal/federation/seams.go`).
- **Known limit, recorded as OL-052:** the root process reads other servers' answers through the network process. Signed answers would close that, but need a protocol change older versions cannot speak.
- **Amended 2026-12-06 (code review of the long run).** *Signing:* the helper signed any JSON object with a discovery or pairing `proto`, and the enrollment-invitation reader ignores unknown keys and their case, so an invitation with a pairing marker added was signed and accepted by another server's invitation reader (shown by test). The helper now accepts only the exact keys this build writes for each of the two message kinds, each once, with values of the right type; no such key matches an invitation field, so the overlap is gone by construction (a fuzz test checks it). Signed bytes are unchanged, so 0.9.14 is unaffected. The existing helper test still requires a body of only `proto` and `type` to be signed, so the type and the presence of each field are not checked yet; that would be the next tightening. *OL-052:* the analysis found that the never-two-copies rule rests on the network process while workload controls are enabled (forged incoming moves); no code change, decision for the maintainer (OL-052).

## D-027 Activity record: what is written, who is named, where it is kept

Decided during the 2026-12-05 long run (F-04, OL-031, OL-044). Default chosen 2026-12-05 by Heath; revisit after lab results.

- **No MOS user name is stored or sent.** An entry says who acted with one of four fixed words: `administrator` (a signed-in session on the page), `console` (a command run as root on the server), `server` (the agent itself) or `peer` (a paired server). The page shows "Administrator on <server>". A user name is personal data, and MOS servers usually have one administrator, so the name adds little. *Revisit* if servers with several administrators need to tell them apart.
- **A closed vocabulary.** The kinds are fixed (`pairing-requested`, `pairing-approved`, `pairing-declined`, `pairing-cancelled`, `peer-added`, `peer-removed`, `pairing-locked`, `pairing-unlocked`, `introduction-refused`, `controls-enabled`, `controls-disabled`, `profile-approved`, `task`, and three reserved for later features: `address-changed`, `alert-raised`, `alert-cleared`). The subject is a key fingerprint, a workload name or a task ID; the detail is a few fixed words. Anything else is dropped when written and again when read from another server. No addresses, paths, host names or free text.
- **Kept beside the tasks.** A new `audit` table in the existing task database on the selected pool. The table is added with `CREATE TABLE IF NOT EXISTS` and the schema number is unchanged, so 0.9.14 opens a database that has the table and ignores it. Limits: 90 days or 10,000 rows, whichever is smaller. Without a pool the newest 1,000 entries are kept in memory and the answer says so. Entries written before the pool is ready are copied in when it is.
- **Each server speaks only for itself.** `GET /v1/activity?since=&epoch=` (paired servers only) returns entries after a cursor: a sequence number within an epoch (the agent's run ID plus a counter that changes when the record moves between memory and the pool). At most 500 entries per answer. Other servers are asked only while a page or the console asks, as for metrics. A server that is older answers 404 and is shown as "no activity record"; one that does not answer is shown as missing.
- **With two processes, the root process owns the record.** The network process may report only what happens inside it: a pairing requested, approved, declined or cancelled, and a refused introduction, at a limited rate (40 at once, then one per two seconds). Adding a server, removing one, the lock, workload controls, profiles and tasks are recorded by the root process from its own actions. A network process that was taken over could therefore add false pairing-request lines, but not false "server added", lock, control or task lines.
- **Console command differs from the sketch.** `nodecontrol-ctl activity [local|cluster] [--since CURSOR]` prints JSON, like `metrics`. Filtering by server and kind is done in the page; the plan's `--node` and time filter were left out to keep one read path.
- **Not recorded yet:** changes made with `nodecontrold peers …` while the agent is stopped (the command edits the registry file directly), and exporting the timeline with the cluster report. Both are noted in OL-044.
- **Amended 2026-12-06 (code review of the long run).** Task changes write their entries inside the task store's own transaction, so the logger's "prune every 100 writes" never counted them: a server with mostly task activity grew past both limits until a restart. The task store now keeps the 10,000-row limit on every task entry (a cheap delete by sequence number) and prunes by age on the first task change after opening, every 100 changes and at least daily while tasks run.

## D-028 A paired server's new address is followed, after the receiver checks it

Decided during the 2026-12-05 long run (OL-026). Default chosen 2026-12-05 by Heath; revisit after lab results.

- **What changes.** A registry entry's address, and nothing else. The key, the node ID, who introduced the server and when stay as they are. No server is added this way.
- **The receiver always checks by connecting back.** Whatever tells it about a new address, it opens a mutual-TLS connection to that address and changes the registry only if the pinned key answers there with the registered node ID. This makes a copied or replayed message harmless: the worst a replay does is one failed connection attempt.
- **Two ways to learn of a change.** (1) The moved server tells each paired server over mutual TLS (`POST /v1/peers/endpoint`, paired servers only), at every start and after its address changes. (2) A paired server's signed LAN announcement from another address than the registry holds starts the same check. The second way covers a server that cannot reach the others first, and servers that were off when the first way ran.
- **Limits.** The new address must be a private address inside the receiver's own subnet and not the receiver's own. One check per paired server per 30 seconds; with two processes the root process also limits registry changes. The body is one field, at most 256 bytes.
- **The moved server follows its own address.** A paired server used to keep its saved cluster address for good. Now, when the saved address is no longer assigned to it and there is exactly one clear new answer (the same rule as the first automatic choice), it saves the new one and tells the others. It checks once a minute (one interface listing). An administrator still cannot pick another address by hand while paired. *Revisit* if a lab server with several LAN addresses picks the wrong one.
- **Allowed while pairing is locked.** The lock means "no new servers". Nobody joins and no key changes here, and a locked cluster (the recommended end state) must survive a new DHCP lease. *Revisit* if Heath wants a locked server to stay fixed to the addresses it knows.
- **Older servers.** 0.9.14 answers 404 on the new route and does not follow announcements; for a link to such a server, remove and pair again as before. The sender treats 404 as "told" and does not ask again in that run.
- **Not covered.** Two paired servers that both change address while LAN announcements are blocked cannot find each other; remove and pair again. A move to another subnet is refused by design. Passing a third server's new address along (F-07, OL-027) stays on hold.
- **With two processes** the network process asks the root process to change the registry (`POST /registry/endpoint`) and to save a new cluster address; the root process checks both again (an enrolled key and node ID only; the own address only when the saved one is gone from the interfaces and the new one is present) and writes the activity entry itself.
- **Amended 2026-12-06 (code review of the long run).** If saving the registry worked but refreshing the network process's copy failed, a retry found the address already saved, skipped the refresh and answered success, so the sender stopped telling while the network process kept the old address. The root process now refreshes the copy on every such request and answers only after that worked; the activity entry is written as soon as the registry changed.

## D-029 Optional 10-digit pairing code

Decided during the 2026-12-05 long run (SECURITY "What is not done yet", item 3). Default chosen 2026-12-05 by Heath; revisit after lab results.

- **A per-server setting, off by default:** `"longPairingCode": true` in the plugin's `settings.json`, read when the agent starts. With it, every pairing that involves this server uses a 10-digit code (one chance in ten billion for a swapped key, instead of one in a million), whichever side starts.
- **Same exchange, longer number.** The code is still derived from both key fingerprints and both committed random numbers. The long form uses its own label (`mos-nodecontrol/pair-code/2`) and the hash modulo 10^10, so the short and the long code of one exchange are unrelated numbers. It is shown as `123 456 7890`.
- **The length is negotiated inside signed messages.** The asking server states the length it wants (`code_digits`: 6 or 10) in its signed request. The approving server uses the longer of that and its own setting, and states the result in its signed challenge. Anything else than 6 or 10 is refused. Removing or changing the field on the way breaks the signature.
- **Never shortened.** A server that wants the long code and gets a challenge that says 6, or says nothing (0.9.14), stops before it reveals its number, so the other server never shows a request, and tells the administrator to update the other server. A server that wants the long code and receives a request without the field (0.9.14) refuses it with the code `long-code`; the 0.9.14 page shows its general "refused, update both servers" message.
- **Setting off on both sides: nothing changes.** Requests carry `code_digits: 6`, which 0.9.14 ignores, and a missing field means 6. Pairing with 0.9.14 works in both directions.
- **Pair all** decides per server. **Introductions** carry no code and are unchanged: a server with the setting on still accepts servers introduced by a cluster member. *Revisit* whether a long-code server should also refuse introductions; today that is the separate `acceptIntroductions` setting or the pairing lock.
- **The setting lives in the settings file, not on the page.** Turning it off from the page would let anyone with a page session weaken it in one click, and settings are read at start anyway. *Revisit* if Heath wants a switch under Manage.
- **Record.** The activity entries for "asked to pair" and "approved pairing" carry the note "10-digit code" when the long form was used; no note means 6 digits.
- **Stored state.** A waiting request keeps its length in `pairing.json` (`code_digits`, absent for 6), so the code on the page survives a restart. 0.9.14 ignores the field.
- **Amended 2026-12-06 (code review of the long run).** A 6-digit request saved before the setting was turned on could be restored and completed after the restart. Now, with the setting on: a waiting 6-digit request on the approving server is closed at start and refused by **Approve**; a waiting 6-digit request on the asking server is withdrawn (with a best-effort cancel to the other server) instead of completed. Approvals already given stay. Never shortened, as before.

## D-030 Notifications when nobody is watching (F-01 brought forward)

Decided during the 2026-12-05 long run. Default chosen 2026-12-05 by Heath; revisit after lab results. Built as described in `docs/ALERTS.md`.

- **Off by default, per server.** Nothing is watched and nothing new is sent until an administrator turns it on under Manage → Notifications. *Revisit* whether the offline notice should be on once a server is paired.
- **An exception to D-021, only while turned on.** A server with the offline notice on asks each paired server once a minute for the new `GET /v1/ping` (enrolled keys only, read-only, answers the node ID and whether that server sends offline notices). 3 missed checks in a row mean offline, 2 good ones mean back. With the notice off there is no timer and no request. Measured on three servers: 2 connections and about 8.4 KB per watching server per minute.
- **0.9.14 keeps working.** An older server answers 404 to `/v1/ping`; it is then asked for `/v1/node` and tried again hourly. It can be watched but does not watch.
- **One sender, without a controller.** Among the servers that have the notice on and still answer each other, the one with the lowest node ID sends; the server the notice is about is not counted. Another server takes over after 5 minutes if the sender is gone too. A per-server choice overrides this: automatic, always, never. This is a tie-break for notifications only; it gives no server any authority over workloads. A split network gives one notice per side.
- **Fixed windows, settable limits.** Pool full 5 minutes, CPU temperature 5 minutes, memory 10 minutes, pool missing 2 minutes; limits 50 to 99 %, 40 to 110 °C, 50 to 99 %. *Revisit* the windows and whether they should be settings.
- **At most one notice per hour per thing, no repeats.** A notice when it starts and one when it ends. A second start within the hour is recorded but not sent. *Revisit* whether a long outage should be repeated daily.
- **Recorded.** Each start and end is an activity entry (`alert-raised`, `alert-cleared`) on the sending server, whether or not MOS took the notification. Settings changes are not recorded yet (*revisit*).
- **Settings in the state folder** (`alerts.json`, written through a temporary file), changed only through the administrator channel of the page; a damaged file turns everything off and is reported. 0.9.14 ignores the file.
- **Alerts only notify.** No alert starts, stops, moves or fences anything.
- **Known limits:** delivery through MOS's notification socket is unobserved (OL-025); with two processes a taken-over network process can fake or hide another server's liveness (false or missing notices only).
- **Amended 2026-12-06 (code review of the long run).** *Settings after a late pool mount:* the settings were read before the state pool might be mounted, so a missing file meant "all off" until the next restart or save; they are now read again once the node identity is ready. *Startup:* docs/ALERTS.md said a server never reached since the agent started raises no notice; the code (and an existing test, `TestNeverSeenAndRemovedServers`) announce it after 3 checks like any other. The docs now say what the code does. A safer default was prepared (a server not reached since watching began is announced only after 10 minutes of misses, so a shared restart gives no false "offline"), but it changes what that existing test pins, so it waits for the maintainer. Default chosen during the long run; revisit after lab results.

## D-031 Saved chart history and a metrics export file (F-05 brought forward)

Decided during the 2026-12-05 long run. Default chosen 2026-12-05 by Heath; revisit after lab results. Built as described in `docs/CLUSTER-DASHBOARD.md` ("Saved history", "Export file").

- **Two longer rings.** Besides 1 hour at 10 seconds and 24 hours at 1 minute, every server keeps 7 days at 5 minutes and 90 days at 1 hour, filled from the one-minute ring (averages, plus the highest CPU reading of the span). *Revisit* the lengths; they cost about 270 KB of memory per server.
- **Saved on the selected pool, on by default.** The 1-minute, 5-minute and hourly rings go to one file, `metrics-history.bin`, in the agent's state folder on the pool: every 10 minutes and once more when the agent stops. Written to a temporary file and renamed. The 10-second ring is never saved. At most 360 KB.
- **Never on the boot disk.** The file is written and read only when the state folder is on a pool and that pool is mounted. A server without a pool behaves as before: history in memory only.
- **A damaged file is discarded** with a warning in the log, and the charts start again from now. Points too old for their ring or dated in the future are left out. After a restart the time the server was off is a gap in the chart, and no average is taken across it.
- **Disk spin-down risk, known and accepted for now.** A write every 10 minutes keeps the pool's disks from sleeping. The interval is a setting (`"historySaveMinutes"`, 1 to 1440), and `"saveHistory": false` turns saving off. Whether the pool is already awake cannot be detected reliably, so there is no "write only when awake" option. *Revisit* after watching spin-down on real servers; a longer default (30 or 60 minutes) loses at most that much of the 24-hour chart at a power cut, nothing of the longer ones beyond their last point.
- **The longer ranges travel only between servers that have them.** A server lists what it offers (`"history": ["5m","1h"]`) in its `/v1/metrics` answer. A server on 0.9.14 lists nothing and is never asked for them (it would refuse the request); it keeps its card and its 1-hour and 24-hour lines. The page offers 7 days and 90 days when at least one server has them.
- **Export: a file, not a listener.** With `"metricsExportFile"` set to a `.prom` path in a folder on a pool, the agent writes this server's own current readings there once a minute in the Prometheus text format, for node_exporter's textfile collector or anything else that reads files. Off by default. No port, no outward connection, own server only, and the same reviewed fields as the dashboard (no addresses, interface names or paths).
- **The export cannot be led elsewhere.** The agent is root and the path is the administrator's choice, so the write starts from the pool's mount point (which must be a mounted filesystem), walks down without following links or leaving that filesystem, and needs the last folder to exist, belong to root and be writable only by root. Otherwise nothing is written and the log says why.
- **The export also keeps disks awake** (a write a minute). That is the price of fresh numbers and is stated where the setting is described. *Revisit* whether the interval should be a setting.
- **Not built:** an HTTP `/metrics` endpoint (a new port needs its own decision), cluster-wide export from one server, a switch for these settings on the page.

D-032 was never assigned: no decision with that number exists in the repository or its history (checked 2026-12-10).

## D-033 Versions at a glance (F-03 phase 1 brought forward)

Decided during the 2026-12-05 long run. Default chosen 2026-12-05 by Heath; revisit after lab results. Built as described in `docs/CLUSTER-DASHBOARD.md` ("Versions").

- **Read-only.** The Cluster view gets a **Versions** section: one row per server with its MOS version, its MOS NodeControl version and whether its MOS NodeControl lists that MOS version as supported. Nothing can be changed from it. No guided update, no remote update, no release check, no new rights.
- **Each server judges only itself.** Every server sends the list of MOS versions its own MOS NodeControl supports (`supported_mos` in the `/v1/metrics` answer). A server is checked against its own list only. A server on 0.9.14 sends no list, and nobody guesses for it from another server's list: the page says "Not reported (older MOS NodeControl)". An absent list is kept apart from an empty one (supports nothing).
- **Untrusted like everything a peer sends.** A received list is cut to 16 entries of at most 32 characters made of letters, digits, dot, underscore and hyphen; the rest is dropped. The page shows every version as plain text. A dishonest server can only misstate its own versions.
- **Warnings, each only when true:** servers run different MOS NodeControl versions; a server's MOS version is not in its own list (its agent will not start after a restart until MOS NodeControl is updated on it, see OL-038); servers run different MOS versions (information only). Always, a reminder to check support before updating MOS, with what each reporting version supports. "Older" is judged on plain `X.Y.Z` only; anything else is just "different".
- **No internet.** The page cannot know a MOS release that no installed plugin lists. That would need a release check, which is not built and needs its own decision.
- **Phases 2 and 3 stay planned** (guided one-server-at-a-time update, then evacuation and rolling updates), after the lab shows evacuation works.

## D-034 Mobile-first layout with container queries

Decided during the 2026-12-05 long run (M9). Default chosen 2026-12-05 by Heath; revisit after lab results. Built as described in `docs/CLUSTER-DASHBOARD.md` ("Layout").

- **Phone first.** The plain rules are the narrow layout; wider layouts are added on top. A browser that ignores the wider rules still gets a page that works at every width.
- **Container queries, not the window.** The page lives inside MOS's WebUI and the card in a Dashboard column, so the window width is a poor guess at the plugin's room. Each view sizes by its own root (`container-type: inline-size`) and each wide table by its own box. This needs Chrome or Edge 105, Safari 16.0 or Firefox 110 (2022 and early 2023). *Revisit* if MOS is used from older browsers. The two viewport breakpoints that existed (640 px, 900 px) were replaced.
- **Never style the host.** Every rule is scoped to the plugin, including the few that reach into Vuetify's components (button height and wrapping, card title wrapping, table cells), which apply only inside the plugin's root. No CSS framework, no new dependency; light and dark still come from MOS's `--v-theme-*` variables.
- **Wide tables become stacked rows** (one markup, `data-label` on each cell, switched by a container query, the pattern of the Versions table). Scrolling sideways inside the table's box was the alternative; stacked rows were chosen because the tables are short and their first column is not always the identifying one. Paired nodes, with seven columns, stays stacked up to 50rem.
- **Touch.** At least 44 px for every control, 16 px field text, chart values by tap (second tap or tap elsewhere closes), nothing shown only on hover. Confirmations stay the browser's own dialog.
- **Behaviour unchanged.** Same buttons, requests and polling, and the existing texts; the only new texts replace hover titles (the card's percentages and "offline" or "update needed", the Node view's busiest and least busy thread, what steal means). The existing page tests pass unchanged.
- **Open:** how MOS's WebUI frames the plugin on a phone has not been seen (OL-053); the local check used stand-ins for MOS's Vuetify components.

## D-035 Small defaults chosen during the 2026-12-06 open-loops run

Chosen by the build agent on 2026-12-06 where an open loop needed a default and the maintainer had asked not to be consulted. Each is small; revisit after lab results.

- **Servers on this network: which columns (OL-054).** Added: Key (the short form the Activity view uses, first 8 and last 4 characters), Last heard, Paired since. Left out: the MOS version. A server's LAN announcement does not carry it, so the column would be empty for every server that is not paired, and for paired servers Paired nodes and the Versions section already show it. With seven columns the table is a table from 50rem of its own width and stacked rows below that, like Paired nodes (D-034).
- **Release size limit (OL-018).** `make hygiene` fails when the files that are or would be committed pass 5 MiB packed with tar and gzip, the form of the source archive MOS downloads. MOS refuses 10 MB; half leaves room for the difference between local gzip and GitHub's archive and for one careless commit, and is nine times today's size. `NC_ARCHIVE_LIMIT` overrides it for a test.

## D-036 Manage sub-tabs: hidden, not removed; counts, not jumps (OL-058)

Chosen by the build agent on 2026-12-06; revisit after lab results.

- **Seven sections, in the order the page had them.** Setup and pairing, This node, Paired nodes, Workloads, Node controls, Notifications, Tasks. Fewer, merged tabs were considered; the maintainer listed these seven, and on a phone the row wraps.
- **Style.** The plugin's own: the pill buttons the Node view uses to choose a server, as a labelled group of toggle buttons. The MOS frontend files saved for reference (tag `0.1.350`) contain no second-level tabs to match.
- **Sections are hidden, not unloaded.** Every section stays in the page and only the chosen one is displayed. A pairing in progress, a typed address, a task being watched and the page's polling are exactly as before, and the page asks the agent nothing more and nothing less. The cost is a slightly larger page in memory.
- **Remembered like the view** (`localStorage` key `nodecontrol.manage`), never in the host's address or router (D-020).
- **Nothing switches by itself.** A new pairing request raises a count on the tab and a notice above the sections with a button; the administrator chooses when to look. Outcome messages moved above the sections so they are seen from any of them.
- **A section without content has no tab.** An unfinished setup opens on Setup and pairing regardless of what was remembered, until a section is chosen by hand.

## D-037 A page as text: read what is drawn, nothing else (OL-055)

Chosen by the build agent on 2026-12-06; revisit after lab results.

- **The report is made from the page as drawn, not from the data behind it.** One small walker (`page/src/copytext.js`) turns the plugin's own elements into text. A report can therefore never hold something the page does not show, and a new card or column is in the report without more code. A second, hand-written text for each view was considered and dropped: it would drift from the page and could leak a field the page hides.
- **Never read:** browser storage, the MOS session, password and hidden fields, text areas, hidden sections, closed "details" blocks, icons. Key fingerprints of 64 hex characters are shortened to the 8…4 form the tables show, wherever they appear.
- **Select-all is fixed with style, selections with a copy handler.** Button labels are made selectable inside the plugin only. A `copy` handler on the plugin's own root element rewrites a selection that lies inside the plugin; a selection that reaches outside it (select-all on the MOS page) is left to the browser, because the plugin must not change how the host's page is copied (D-020).
- **Charts in words.** Each full chart carries a hidden sentence with the newest, lowest and highest value per line, read by screen readers and copied. The small line drawings on server cards are left out; the value is next to them.
- **No clipboard, no failure.** Where the browser refuses the clipboard (plain HTTP), the report is shown in a read-only text box. The old `document.execCommand('copy')` is not used.
- **Where the button is.** One quiet text button under the page title, the same on every view.

## D-038 Pool percentage: in use out of usable, as `df` and MOS show it

Chosen by the build agent on 2026-12-06; revisit after lab results.

- **The cause.** The agent computed "used" as size minus the space available to ordinary users. A filesystem's root-only reserve (5 % of an ext4 filesystem by default) is neither available nor in use, so it was counted as used: 7 % where MOS showed 2 %.
- **The figure now:** `(size − free) / (size − reserve)`, the "Use%" of `df`. It was preferred to "in use out of the raw size" because it reaches 100 % exactly when the pool refuses the next write, which is what a pool-full limit is for; the two differ by at most the reserve's share. The saved MOS sources do not include the code of MOS's own Pools card, so "matches MOS" rests on the lab observation (2 %) and on this arithmetic, not on reading MOS's formula.
- **Sizes shown** stay the raw size ("20 GiB of 1,000 GiB"), with the percentage and the reserve beside them in the Node view, as `df` shows size, used and percentage side by side.
- **On the wire:** one new optional number per pool, `reserved_bytes`, left out when zero. Servers on 0.9.15 or earlier ignore it and do not send it; they are shown with the old figure until updated. A reserve that cannot be right (larger than the size, or not fitting beside the available space) is dropped, so a pool can read fuller than it is but never emptier.
- **The pool-full limit uses the same figure.** A limit set under 0.9.15 on a filesystem with a reserve is now reached slightly later: the available space at that moment is smaller by the limit's remainder of the reserve (5 % reserve, limit 90 %: 9.5 % of the size still available instead of 10 %). The limits and their range (50 to 99) are unchanged; no saved setting is rewritten.
- **"Not read yet".** For five minutes after its start the agent says `pools_pending` while it finds no pool, or while the pool it uses is not mounted, and looks again at every 10-second sample. The page says "not read yet" for that server and counts it beside the cluster total. Five minutes was chosen as clearly longer than a MOS boot needs to mount pools; a server with no pool at all says "not read yet" for that long after each start, then "No pools reported".

## D-039 Optional automatic pairing lock (OL-030)

Chosen by the build agent on 2026-12-06; revisit after lab results.

- **Off by default, per server.** Nothing changes for a server until an administrator chooses a period. The page offers Never, 15 minutes, 1 hour, 4 hours and 24 hours; the agent takes any whole number of minutes from 5 to 10080 (7 days), or 0 for off. No period is suggested as "the" default: the first choice in the list is Never.
- **The rule.** The server locks pairing the chosen time after the latest of: the last server added to its registry, the moment the period was chosen, the moment pairing was last unlocked. Counting from the choice and from the unlock is what keeps the server from locking at once when the setting is turned on long after the last pairing, or right after an administrator unlocked to add a server.
- **It only ever turns the lock on.** The lock itself is the same marker and the same steps as **Lock pairing**. Nothing in this feature unlocks, and any doubt (a setting or registry that cannot be read) means "do nothing". A damaged setting is "off", said on the page; a lock that is on stays on.
- **Who decides.** The root main process, every 30 seconds. The setting is its own file, `pairing-autolock.json`, in the state folder; it is not copied to the network process and no helper request reads or changes it, so the helper's closed list (D-026) is unchanged. Unlocking first restarts the period and then removes the lock marker; if the restart cannot be saved, the unlock is refused, so a server never ends up unlocked with a lock that is already due.
- **An "added" time in the future is not counted.** With the network process on its own, that time is supplied by the network process. Left out, it can only make the lock come sooner.
- **The record.** The lock is written as `pairing-locked` by the actor "server" with the detail "automatic"; a change of the period as the new kind `pairing-autolock` by the administrator. The status answer has one new optional object, `pairing_auto_lock`; older pages ignore it and a page on an older agent shows the choice as Never.
- **Not done:** a cluster-wide setting (each server decides for itself, like the lock); a notice through MOS when the lock happens (the Activity view and the page say it); a setting in the optional settings file (the period lives with the other pairing state, where the page can change it).

## D-040 The rest of F-01: task notices and a record of settings changes (OL-041)

Chosen by the build agent on 2026-12-06; revisit after lab results.

- **Task results in Notifications.** A new choice, "Tell me when a task on this server finishes or fails", saved as `tasks` in `alerts.json` and left out of the file while off, so the file keeps its 0.9.15 form. It sends the notice the `notifyTasks` key of the settings file already sent; either one turns it on, and the key keeps working. It does not start the once-a-minute checks and has no cool-down: tasks are started by a person, one notice each.
- **No second record for task notices.** Every task already has its own entry in the Activity view.
- **Settings changes are recorded** as the new kind `alert-settings`, by the administrator, with every setting after the change in fixed short words ("servers on, sender auto, pool 90, …"), which the page writes out in full. Saving the same settings again records nothing. The entry holds no address and no name.
- **The start-up grace is still not applied.** The patch in the workspace (`testing/alerts-startup-grace/`) changes the rule an existing test pins (a server that is already down when the agent starts is announced after 3 checks). That choice stays with the maintainer (D-030 note).

## D-041 Control messages are signed by the root processes (OL-052)

Chosen by the build agent on 2026-12-06 after the maintainer asked for the gap to be closed; reviewed by a second model before merging; revisit after lab results.

- **Why.** With two processes (D-026) TLS ends in the unprivileged network process. A root process could not tell a control message written by another server's root process from one made up by its own network process. A forged move could start a workload on two servers; a forged answer could let the retained copy be deleted.
- **What.** The sending root process signs every `/v1/control/…` request, and the answering root process signs its answer, with the node's Ed25519 key. A request's signature covers sender, recipient, method, path, a random number and the body; an answer's also covers the request's random number and body, and the status. The key is accepted only when it is the one the verifier's own registry holds for that node ID.
- **No new helper request.** The root process signs by itself; the network process forwards one more header. The helper's closed list (D-026) is as it was, and the signed text has a shape the helper never signs.
- **A record of signers.** The first verified signature from a server is written to `control-signers.json` (root only, not copied to the network process) before the message is acted on. From then on nothing unsigned is taken in that server's name, and not the same node ID under another key. Entries are never removed by the agent: a node ID and its key are created together, so a server that really has a new key also has a new node ID.
- **The rule for servers that do not sign (0.9.14, 0.9.15).** Chosen so that nothing is less safe than before and the main rule never rests on an unsigned message:
  - unsigned `placement`, `compose-placement`, `prepare` and `commit` requests are always refused;
  - unsigned answers are taken only to `command` and `disconnect`, only from a server that has never signed;
  - every other unsigned request from a server that has never signed is handled as 0.9.15 handled it.
  The cost: no move, no placement and no removal of retained data between a signing and a non-signing server. A move to a non-signing server stops at the first check, before anything is fenced. This was preferred to accepting unsigned "prepared" and "activated" answers from older servers, which would have kept one-way moves working but left the "move looks finished" lie in place for exactly the servers that cannot be told apart from a lying relay.
- **No clocks.** Signatures carry no time, so servers with different clocks keep working. A genuine message sent again is covered by what already made retransmissions safe: a move request by its transaction and authority epoch, a command by its request ID (task rows are kept), an answer by the request it is bound to. A feature that adds a request without such a tie (power actions, OL-047; a remote command, OL-056) must add its own before it relies on this.
- **A node ID keeps its first key.** Added after the review: `node-keys.json` (root only, not copied to the network process) holds every node ID this server has enrolled with its key fingerprint, is filled from the registry on first use, and is checked on every registry change. A node ID on record cannot be enrolled under another key. Without it, a server that had not yet signed could be removed (by a made-up unsigned "remove link", or as a taken-back introduction) and replaced by an impostor while pairing was unlocked.
- **Refusals are recorded** as the new kind `control-refused` by the actor "server", at most once an hour for each server and reason. **Accepted unsigned messages are recorded** as `control-unsigned`, at most once a day for each server, so a server that should sign and is seen unsigned shows up.
- **No answer in place of a signed one.** If the answering root process cannot sign, or its handler fails, it sends 503 without a body, never the unsigned answer.
- **What the review found** (second model, 2026-12-06; verdict "safe to merge after the listed fixes"): the re-enrolment gap and the missing entry for accepted unsigned messages (both fixed as above); an unsigned fallback answer when signing failed (fixed); moves under way across a mixed update stay stopped (documented, INSTALL.md); late delivery of a held-back genuine message, the request-ID protection resting on the task history, and the two records never shrinking (documented as known limits in PRIVSEP.md and THREAT-MODEL.md).
- **Left as it was, by choice:** `disconnect` still accepts an unsigned request from a server that has never signed, so a 0.9.15 server can still remove its link here; with the node-key record that can only take a link away. Removing an introduced link does not ask whether pairing is locked (it only removes). Both are for the maintainer to tighten once no 0.9.15 server is left.
- **Not done:** hiding control messages or archives from the network process; removing an entry from the record of signers or of node keys from the page or a tool; a greeting right after pairing. A server learns that another one signs at their first control message, which happens when an administrator first uses a control between the two. Until then the other server counts as one that has never signed, which is the 0.9.15 position for the requests that stay open, and never for a workload, a placement or an answer during a move. A signed greeting sent by each root process after pairing or at start would close that window for up-to-date servers, but it is traffic between servers that no page asked for (D-021); that exception is the maintainer's to make.

## D-042 Reading the MOS version without `jq`: a strict reader, not a guess (OL-022)

Chosen by the build agent on 2026-12-06; revisit after lab results.

- **Why.** The start gate (D-003) trusts the version this function prints. With `jq` it reads the file properly. Without `jq` it used two `sed` lines that took the first `version` and `channel` they found, so another part of the release file could be taken for the MOS version: a supported version read from an unsupported MOS, or the other way round.
- **What.** `nodecontrol_release_fields` in `functions` reads the file character by character in plain bash, keeps track of objects, lists and text, and returns only the `version` and `channel` directly inside the top-level `mos` object (or at the top level when there is no `mos` object), which is where `jq` looks. It refuses a file with a backslash, a key given twice, two `mos` entries, `mos` as a list, a version or channel that is not text, an unfinished file, and a file over 16 KiB. A refusal means "cannot determine the MOS version", and the plugin does not start: the same as before for an unreadable file.
- **Where it differs from `jq` on purpose.** `jq` takes the last of two equal keys and reads escaped text; the reader refuses both. MOS writes neither. Refusing is the conservative side for a start gate.
- **Not removed.** MOS ships `jq` today, so the reader is a fallback. Removing it would make the plugin depend on `jq` staying in the image, and the existing hook test requires an answer without `jq`.
- **Tests.** `tests/release_fallback_test.sh` (new, part of `make test-shell`); `tests/functions_test.sh` unchanged and passing.

## D-043 One line for the supported MOS versions; the gate stays as strict as it was (OL-038)

Chosen by the build agent on 2026-12-06; revisit after lab results.

- **Why.** A new MOS version stops the agent until a plugin release names it. That is on purpose (D-003), but adding a version meant editing four files by hand in four notations, and one of them forgotten would have given a plugin that installs and then refuses to start, or the other way round.
- **What.** The list is the one line in `SUPPORTED_MOS`. `tools/supported-mos.py write` (`make supported-mos`) rewrites exactly one or two lines in each of the four files; `check` (`make check-mos`, part of `make test`) fails when a file differs. The four files keep their own copy, because each runs where the others are not there: the hooks are sourced by MOS, the installer runs before anything is installed, the diagnostic tool is run alone.
- **Not done, on purpose.** Nothing reads the list at run time from outside the package, nothing fetches it, there is no setting to add a version on a server, and no "start anyway" switch. Each of those would let the agent start on a MOS version nobody checked. If the wait for a plugin release becomes a real problem, the next step is the maintainer's: for example a signed list in the plugin's own repository. That is a design question, not a fix.
- **The tests that name versions stay hand-written.** They fail when a version is added, and that failure is the reminder to read what changed in MOS first.

## D-044 Folders are held by descriptor, so MOS's own pool layout can be used as MOS made it (OL-061)

Chosen by Heath on 2026-12-06 (the safe-handle approach); details by the build agent; revisit after lab results.

- **Why.** The root helper refused every folder above a path it used unless root owned it and no group or other could write to it. MOS 0.6.4 makes a pool's mount point owned by its `mos` account, the `lxc` folder on the pool mode 777 and each container folder 770, so every preparation and move on a stock server was refused. The rule kept a local user from renaming or replacing a folder under the root helper so that it reads, archives, unpacks or deletes something other than what was checked. That threat stays; only the way of keeping it out changes.
- **What.** `Tree` in `runtime/runtime.py` opens every folder from `/` one name at a time with `O_DIRECTORY|O_NOFOLLOW`, checks what it opened with `fstat`, and keeps it open. Later work goes through the open folder (`/proc/<helper>/fd/<n>/…`), never by resolving the name again. The rule depends on the folder's place:
  - outside the pool (the boot disk and the folders above the mount point): owned by root, not writable by group or others, as before;
  - the mount point: it must be the root of the mount the mount table lists for the selected pool (mount ID), owned by root or by MOS's `mos` account, not writable by group or others. Its owner can rename what lies directly below it, so nothing there is believed until it is opened and checked;
  - `.mos-nodecontrol` and below: owned by root, mode 700. The top folder must be exactly that and is never changed, because the mount point's owner could rename a stranger's root folder into its place. A folder below it whose mode only drifted (read or search for group or others, never write) is set back to 700. Missing plugin folders are created with mode 700 only below an existing `.mos-nodecontrol/<child>` (for example `templates` and `authority`); the helper never creates `.mos-nodecontrol`, `identity` or `transfers`.
  - a declared base, that is the LXC folder, the Docker folder and MOS's Compose AppData folder: owned by root; group or other write is accepted only here, because the helper uses nothing inside them without opening and checking it;
  - every other folder on the pool (a container folder and what is below it, a Compose project folder, a data folder's parents, a Docker volume's folders): owned by root, not writable by others, group write only for group 0.
- **The checked folder is bound to the workload.** The LXC base the walk opened must be the folder the LXC tools use (`lxc.lxcpath`, a bind mount on MOS); the container's configuration is read through the open folder and must name that folder's own `rootfs`, the profile's name and pinned MAC, and match the template. A renamed sibling container fails these checks.
- **Native tools.** `lxc-*` and `docker compose` take the workload by name. Before and after each call the helper checks that every name it gives them still reaches the open folder (container or project folder, data, definition, state, transfers, and for LXC the name under `lxc.lxcpath`); a change fails closed and the agent's existing error path applies (the source stays fenced). A rename of workload data checks the moved object's identity before and after and puts it back when it is not the one checked. `find`, `du` and `tar` get descriptor paths.
- **Not changed.** MOS's folders keep their owner and mode. `private_file` is as strict as before. The Go agent's own pinning of `.mos-nodecontrol/transfers` (`mos.OpenPoolDir`) is unchanged; the helper now checks that the folder the agent hands it is the one its own walk opened.
- **Residue (written down in `docs/THREAT-MODEL.md`).** MOS runs containers from a world-writable folder; any local user can rename container folders in it while a native tool works by name, and a swap that is undone within one call cannot be seen. The mount point's owner (`mos`) can do the same for folders directly on the pool. The plugin cannot make that safer than MOS does; it can only refuse to act on anything it did not check.
- **Tests.** `tests/folders_test.py` (new; other owners modelled through the injectable `runtime.folder_stat`, MOS's account as uid 500). `tests/runtime_test.py` and `tests/provision_test.py` now run the real walk on their fixtures instead of switching the check off.

## D-045 A move plan only reads, and asks the destination through one signed, read-only request (OL-059)

Chosen by the build agent on 2026-12-06; revisit after lab results.

- **What.** A new task, `plan`, works out what a move of one LXC container or Compose project needs and records it as one task event (`plan {json}`). It reads the container's configuration or runs the existing read-only Compose mapping (`runtime/compose_plan.py`, side `source`), measures the data with `du --one-file-system`, and asks the destination for its facts through a new signed control request, `plan-facts`. The source sends the workload as the placement check describes it (kind, name, memory, sizes, network, MAC) and the ports it publishes. The destination reads the same facts its own placement check uses (MOS release, pool mount and free space, `MemAvailable`, processor flags, network interfaces, MAC addresses of its interfaces and containers, workload names, and for Compose the read-only destination mapping), runs the real `migration.Evaluate` itself, and answers with the reasons, its MOS version, processor type, pool name, free memory and space, and which of the asked ports are in use. Like `PlacementCapacity`, the answer leaves out its interfaces, addresses, other workloads and other listening ports. Nothing is written on either server except the task record.
- **Why a new request and not `preflight`.** `preflight` needs a move profile on both sides, which only preparation creates; the plan has to come before preparation. `plan-facts` is accepted only signed (it is in `signedOnly`, D-041), only from a paired server, and only while workload controls are on; it decides nothing. An older destination answers "not found", and the plan says to update it or use Advanced.
- **Memory.** The memory to plan for is the workload's own limit when it has one (`lxc.cgroup2.memory.max`, or the cgroup's `memory.max` for every container of a Compose project), moved unchanged; otherwise measured use (`memory.current`) plus a quarter, at least 64 MiB. No limit is ever set. When neither can be read (a stopped container without a limit), the page asks; nothing is guessed. The cgroup paths (`lxc.payload.<name>`, `docker/<id>` or `system.slice/docker-<id>.scope`) rest on LXC and Docker defaults, not on a MOS server.
- **Sizes.** The archive and unpacked-data limits are the measured size plus the same margin. The move's own source check still counts the real size before it stops anything.
- **Ties.** The plan lists what binds a workload to its server: networked mounts and volumes (refused, D-046 keeps it so), host folders, devices, a second interface, fixed addresses in the configuration, settings preparation does not carry over, a missing fixed MAC, and published ports already used on the destination (a warning). Each says what to do.
- **The plan is advice.** Preparation, the placement check and the move run every check again on both servers. A plan that says yes never lets anything through that they refuse.

## D-046 The automatic move runs the three existing steps as one task and stops at the first refusal (OL-059)

Chosen by the build agent on 2026-12-06 from the maintainer's decisions of the same day ("like Proxmox": pick, pick, confirm once).

- **What.** A new task, `auto-move`, takes the workload, the destination and the plan's memory and storage sizes, and runs `prepare-lxc` or `prepare-compose`, then the placement check (`preview`), then `move`, in one task with one confirmation on the page. It adds no operation to the root helper and no path around a check: each step is the same code an Advanced move runs, with its own fences, authority epoch and start gate.
- **Stops, never retries.** The first refusal ends the task with the refusal and one sentence on where the workload is, taken from the ownership record: before the fence "nothing was stopped; the workload still runs on this server"; fenced "stopped and fenced on this server and runs nowhere; use Reconcile move"; after ownership passed "use Reconcile move to finish it".
- **After a restart.** A plain `move` task resumes by itself after the agent restarts or controls are unlocked again. An `auto-move` task does not: it is marked interrupted like other tasks, and the move is finished with **Reconcile move**, which the page already offers for every unfinished move. Resuming it would run preparation again on a workload that may be fenced.
- **Not in automatic mode.** A new name on the destination, evacuation, and workloads with networked connections (checked and warned about only, the maintainer's decision; design for later in `docs/proposals/OL-059-network-connections.md`). Advanced mode is the old three steps, filled in from the plan.

## D-047 One word for each thing on the page; every action names its server (OL-060)

Chosen by the build agent on 2026-12-06 from the maintainer's decisions of the same day and the outside review; the full table is `docs/proposals/OL-060-proposal.md`.

- **Words.** **Server** for a MOS computer running the plugin, **this server** for the one whose page is open, **linked server** for another server with a saved link, **link** for that saved relationship, **pair** for the act of asking and approving by code, **cluster** for this server and the linked servers it reports on. **Server ID**, **key fingerprint**, **plugin storage**, **move** (not migration), **source server**. Workload kinds are written out: LXC container, Docker container, Compose project.
- **Every action names its server.** Each confirmation, refusal and task receipt for a workload or move names the server it acts on; a move names its source and destination. Removing a link names both servers, shows the address and full key fingerprint, and says other links are unaffected. Permanent deletion of retained source data is worded as permanent, names the destination to verify, and is never next to resuming a move.
- **What keeps its old words.** Console commands and their output, setting names, every request field and action name the page sends, API fields, the downloaded JSON report, internal ids and saved browser choices, and messages written by the agent. Changing any of these would break scripts or older servers; the page translates for display only.
- **Phone.** Not a design target (OL-053); the existing narrow layout is kept, not extended.

## D-048 Adopt the rebased source-findings commit, not the original (POSTLAB M0)

Chosen by the build agent on 2026-12-08; revisit only if the maintainer wants the original commit's history.

- The handoff named `1df4417` (cut from `d578904`). By the time the build started, the branch `claude/source-findings` held `a50f943`: the same change rebased onto `main` = `9c5d1df`, with its open-loop rows already renumbered so that the IDs on `main` keep their meaning and a new OL-069 for the suspected MOS Compose autostart bug. `git range-diff` shows only the renumbering. Adopting `a50f943` is the conservative choice: no second conflict resolution by hand.
- Wording that said "for 0.9.21" became "unreleased": `VERSION` stays 0.9.20 and no release is made in this run.

## D-049 Why a start failed: a fixed class from LXC's own log, never its text (OL-064)

Chosen by the build agent on 2026-12-08; revisit after lab results.

- **LXC.** The helper starts a moved container with `lxc-start -o <state>/startlogs/<id>.log -l ERROR`. The folder is created by the helper inside the plugin's root-only state folder (mode 700), held by descriptor and checked before the start; the file is removed before each attempt, so it holds one attempt. ERROR, not INFO or DEBUG: error lines are enough for every class, and fewer lines means less of the container's configuration on disk. The helper reads at most the first 64 KiB.
- **Classes.** Start check refused (`gate`), settings (`config`), network device (`network`), root filesystem or mount (`rootfs`), and `unknown`. A class is decided from the module and message fields of LXC's log line, never from the container's name, which appears in every line. When several match, the earliest step of LXC's start wins (a refused gate comes before the network).
- **Compose.** After `compose up --wait` fails, the class comes from four fields of `docker inspect` per project container: status, exit code, out-of-memory flag and health status (`exited`, `unhealthy`, `oom`, `missing`, `unknown`). No Docker or Compose text is read. A design note was not needed: these fields hold only enumerated values and numbers.
- **What crosses.** The helper's message is fixed text, the class word, its plain words and the log path (built from the configured state folder and the workload ID). The helper also writes the class word alone to `startlogs/<id>.start`; the agent reports it in the workload controls status (`start_failure`, `start_log`) only if it is one of the known words, and the page maps it to its own words. The rule that no native output crosses the helper boundary is unchanged.
- **Bound.** With `-l ERROR`, a running container adds lines only when LXC itself reports an error. The log is not truncated while the container runs; the next attempt replaces it.

## D-050 Containers that share a network: refuse across the move boundary, both ways (OL-066)

Chosen by the build agent on 2026-12-08; revisit after lab results.

- **What is refused.** A Compose service with `network_mode: container:<x>` or `service:<x>` (refused at preparation with both names; before, it fell under the general "setting outside the portability profile" refusal), and any container on the source server whose network mode is `container:<y>` where `<y>` is a container of the project being moved, by name, full ID or an ID prefix of at least 12 hex characters (refused in the automatic plan, at preparation and in the source check at move time, before anything is stopped). A `service:` pair inside one project is refused too: moving pairs together is not built in this milestone.
- **Why both directions.** The child that moves without its parent would not start on the destination; the child that stays without its parent is left without a network, and MOS's Docker watchdog acts on such pairs. Neither breaks the main rule by itself, but a half-moved pair is a state the plugin should never create.
- **Names in messages.** A name is shown only if it fits Docker's name syntax; otherwise the message says "another container". No other text from `docker inspect` is used.
- **Start paths.** Every way MOS 0.6.4 can start a container is listed with file and line in `docs/mos-platform-notes.md`. One gap: restoring a MOS backup or snapshot taken before preparation (OL-070), documented as an operator rule; not buildable in the plugin.

## D-051 The page shows names, the records keep IDs (OL-065)

Chosen by the build agent on 2026-12-09; revisit after lab results.

- **Names on the page.** Task texts, move checks and activity lines replace a workload or server ID the page knows with its name, and keep the ID as hover text. An ID the page cannot name is shown as it is.
- **IDs in records.** Activity and task records, the console and copied diagnostics keep the IDs: an ID identifies a workload across servers, a name can repeat or change.
- **Two states, two lines.** "Accepting workloads" and "Workload controls locked" are shown as separate lines, each with what it means; the second keeps its wording because copied texts use it.
- **Server column.** Hidden on screen in the per-server Workloads tables but kept in the markup, so copied tables keep their columns. Desktop layout only (OL-053).

## D-052 A pool that holds this server's state keeps its plugin folder (OL-062)

Chosen by the build agent on 2026-12-09; revisit after lab results.

- **Marker.** The location record on the boot device, written at setup, is the marker OL-062 asked for: it already makes the agent refuse a missing identity. No second marker is written.
- **No fresh folder.** From the moment the agent knows its identity lives on a pool (created, loaded, or named by the record), nothing in the agent creates `.mos-nodecontrol` on that pool again; logs, tasks, transfers and the authority ledger refuse with a message that says to put the folder back. A link or a file in its place is refused the same way.
- **Recovery.** Putting the folder back and restarting the plugin. Adopting a pool that was wiped on purpose means removing the record by hand; this server then starts with a new ID. No command does this, because it is rare and gives up every fence the server held.
- **Not weakened.** The helper's own refusal (it never recreates state) is unchanged; this only stops the agent from creating what the helper would refuse.
- **Changed 2026-12-09 (M-05, CANDFIX F6):** when the boot device's record names this server's identity, the pool is marked as keeping its folder at the agent's first step, right after its lock, so logging and the task store cannot create `.mos-nodecontrol` before the identity check refuses.

## D-053 The network process confines itself with Landlock, and falls back to unconfined (OL-063)

Chosen by the build agent on 2026-12-09; revisit after lab results.

- **Why Landlock.** A mount namespace needs privileges the network process does not have once it runs as its own user, and would have to be made by the root main process with more moving parts. Landlock is unprivileged, needs only `no_new_privs` (already set), and is inherited across `exec`.
- **What it may do.** Write and read in its own folder in RAM; read `/proc`, `/sys`, `/etc`, `/usr`, `/dev/null`, `/dev/urandom`; execute its own binary. Nothing else on the filesystem.
- **Fallback.** On a kernel without Landlock, or if the kernel refuses the rule set, the process runs as before (unprivileged user, `no_new_privs`) and the health report says `none: …`. Refusing to run would take the whole cluster link down on such a kernel, for a protection that is in addition to the existing one. Network rights (Landlock ABI 4) are not restricted: the process's job is the network.
- **What the main process trusts.** Only the fixed confinement lines; any other text from the network process is logged as before.
- **Changed 2026-12-09 (CANDFIX F6):** the binary rule is made on `/proc/self/exe` itself, not on the path it names. After an update replaced the file, that path is gone ("(deleted)") and the rule could not be made, so a network process restarted then ran unconfined until the next plugin restart.

D-054 to D-059 were never assigned: no decision with those numbers exists in the repository or its history (checked 2026-12-09). The numbering simply goes on at D-060.

## D-060 The rest of F-04: console changes are recorded, and the timeline is in the report (OL-044)

Chosen by the FEATURES build agent on 2026-12-08, from the maintainer's delegation of the same day ("decide the best course and do the thing"); revisit after lab results.

- **Console changes to the links are recorded.** `nodecontrold peers accept` and `nodecontrold peers revoke` edit the registry file directly, also while the agent is stopped, so until now they left no trace in the Activity view. The command now appends one line per change (`peer-added` with the detail `invitation`, or `peer-removed` with the detail `console`) to `activity-pending.jsonl` in the state folder: root only, mode 600, no links followed, at most 64 lines. The agent takes the lines into the record, in order and with their own times and the actor `console`, when it starts and whenever it is told to reload its links (the command does that when the agent runs), then removes the file. Only those two kinds are taken from the file, and every field passes the same vocabulary check as any entry, so the file cannot add anything else to the record.
- **One writer.** The console command still never opens the task database; the agent stays the only writer of the record. A change made when the file is full is still made and the command says it was not recorded.
- **The timeline is in the downloaded report.** **Download cluster report (JSON)** now holds `activity`: the entries the Activity view shows (every server's own record, merged by time, each labelled with its server, with the page's wording beside the fixed fields) and the notes about servers that did not answer or keep no record. It is fetched when the report is made, with the same request the Activity view uses; nothing new travels between servers. The copied text report already includes the Activity view when it is the view on screen (D-037).
- **Not done:** a filter of the report by server or time (the report is everything the page knows; filtering stays in the view).

## D-061 The start-up grace for offline notices is a choice, off by default (OL-041)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **The question left by D-030 and D-040.** A server not reached since watching began (agent start, or the offline notice turned on) is announced after 3 missed checks. After a shared power cut, a server that needs longer to come up gives an "is not answering" notice and soon after an "is answering again". A 10-minute grace for such servers was prepared but changes the rule an existing test pins (`TestNeverSeenAndRemovedServers`, and `coldstart_test.go`).
- **Decision: a choice, not a new default.** Both answers are defensible: without the grace a server that really stayed off after a power cut is announced 7 minutes sooner; with it, a slow start gives no false pair of notices. A per-server choice lets the administrator take the side that matters on that server, and the existing rule and its tests stay exactly as they were. Under **Manage → Notifications**: "After this server starts, wait 10 minutes before calling a linked server offline", saved as `grace` in `alerts.json` and left out of the file while off, so older versions read the file as before. The activity entry for a settings change names it only when on (", grace on").
- **What it changes.** Only servers in the state "not yet reached since watching began". Once a server has answered, the 3-check rule applies again, also with the choice on. The notice says how many checks were missed (with the grace, 11 or more). It needs the offline notice on; the box is disabled otherwise.
- **Not done:** a daily repeat for a long outage. One notice when it starts and one when it ends is what keeps notices worth reading (D-030).
- **Tests.** `agent/internal/alerts/grace_test.go` (the prepared tests from the workspace, run with the choice on, plus the 3-check rule without it, a later outage with it, and the file and words); `page/tests/alertsgrace.mjs`. No existing test changed.

## D-062 No HTTP metrics endpoint; the export interval is a setting (OL-045)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **No `/metrics` endpoint.** D-031 left it as its own decision. It is not built: it would be a new listening port on every server that turns it on, with its own question of who may read it (an open port shows every number to the LAN; a protected one needs credentials in a scraper), for exactly the numbers the export file already gives to node_exporter's textfile collector, which anyone running Prometheus usually has. The plugin's rule of no new ports and no outward connections stays whole. Revisit only if someone shows a monitoring setup that cannot read a file.
- **The export interval is a setting.** D-031 asked whether it should be one, because a write a minute keeps the pool's disks awake. `"metricsExportSeconds"` in `settings.json`: 15 to 3600, default 60 (unchanged), `0` counts as absent, a value outside the range stops the agent with a message like every other setting. Read at start.
- **Not done:** a page switch for the export (settings stay in the file, D-031), cluster-wide export from one server.
- **Existing test touched:** `agent/internal/config/optional_test.go` gets one case for the new key. That test is built to fail until every settings key has a case ("add one with a value that is not its default"); the case adds a check and weakens none.

## D-063 Storage health reads what MOS already records; two optional notices (OL-046, F-06)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **Data source: MOS's own files (choice (a) of F-06), read as files.** Disk health comes from the state files MOS's smartd writes to `/var/lib/smartmontools` (MOS configures smartd with `-n standby,q`, so smartd itself skips a sleeping disk, and MOS's own SMART page reads the same files). Parity comes from what MOS's `mos-snapraid` script leaves: `/run/snapraid/<pool>.socket` while an operation runs, the last output of each operation in `/var/log/snapraid/<pool>-<operation>` (or `<pool>-<date>-<operation>` with "preserve logs"), judged by the same `summary:exit:` and `msg:fatal:` lines the script uses for its own notice, and the last check result in `/boot/config/snapraid/<pool>.results`. Sources and lines are in [docs/mos-platform-notes.md](docs/mos-platform-notes.md). No MOS API call, so no credential (D-021 is kept); no `smartctl` or `snapraid` run, no disk device opened, nothing written under `/boot/config` (only read). Reading is every 30 minutes, first 30 seconds after start.
- **Privacy.** Disk serial numbers are in smartd's file names; they are used only to find the kernel name through `/dev/disk/by-id` and are never kept, logged or sent. A disk is its kernel name, model, interface, temperature, the sector counts (5, 197, 198, 187), the CRC count (199), power-on hours and the ATA error-log count.
- **Pool-full forecast.** The saved history holds no pool figures, so a separate record, `storage-history.json` in the state folder, keeps one point per pool every 6 hours (used and total bytes, at most 360 points, 90 days) and the last sync and scrub seen (MOS's logs are in RAM and gone after a reboot). It is written only when it changed and only while the state folder is on a mounted pool, like the saved history; a damaged file starts again with a warning. The forecast is a least-squares line through the last 14 days since the pool's size last changed; it needs a week of points; "rising" with a number of days only when the pool would fill within a year.
- **Between servers.** A new enrolled, read-only route `GET /v1/storage` (and the helper route `GET /storage` with the split), asked only while the Cluster view is open (every 5 minutes) or the console asks (`nodecontrol-ctl storage [local|cluster]`). Every received answer is bounded (64 disks, 16 pools) and cleaned field by field.
- **Notices.** MOS already notifies about SMART changes and about a SnapRAID run that fails, so the plugin sends no disk notice. Two optional notices, off by default and left out of `alerts.json` while off: `parity_days` (1 to 90: a pool with parity has had no successful sync for that long; unknown, so silent, while no sync is known or an operation runs) and `forecast` (a pool expected to be full within 14 days). Condition keys `parity-<pool>` and `forecast-<pool>`, record details `parity` and `pool forecast`.
- **Not done:** disk temperature history, per-disk I/O, unsynced-change counts (they need `snapraid diff`, a command that spins up every disk), and a separate Storage tab: the card sits on the Cluster view.
- No existing test changed.

## D-064 Read-only queries keep no administrator check of their own; MOS refuses other users first (OL-035)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation, from MOS's source; revisit if the lab shows a non-administrator getting an answer.

- **The fact.** MOS mounts `/api/v1/mos` (with token check) before `/api/v1/mos/plugins` (mos-api `src/index.js` L176 to L181), and the router behind `/api/v1/mos` begins with `router.use(checkRole(['admin']))`, with no route before it (`src/routes/mos.routes.js` L673). Express passes every request under `/api/v1/mos/…` through that router first, so `POST /api/v1/mos/plugins/query`, the only way the page runs `nodecontrol-ctl`, is refused for a user who is not an administrator before the plugin runs. The note in [mos-platform-notes.md](docs/mos-platform-notes.md) that left this open is updated.
- **Decision.** No change: `status`, `peers`, `workloads`, `tasks`, `metrics`, `activity`, `alerts` and `storage` stay readable without the sealed administrator session. Adding that check would take the queries away from the root console (the MOS query runner and a root shell reach the same socket) and cost two queries and a token check on every page refresh, for no gain. Every action still needs the sealed session.
- **Left:** one check on a server with a non-administrator account (OL-035 under "Needs a real MOS node"). The optional setting designed on 2026-12-06 is built only if that check ever gets an answer.

## D-065 A server with several LAN addresses keeps asking instead of guessing (OL-026)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- Address changes between paired servers were built in 0.9.15 (D-028). The question left was which address a server with several LAN addresses takes when its saved one goes away. The rule stays as built: the one private address on the interface with the lowest-metric default route; with several addresses there, two default routes of equal metric or none, nothing is chosen, the old address is kept, the page says so and an administrator chooses ([PAIRING.md](docs/PAIRING.md) "Cluster address"). A wrong guess would announce an address the other servers then check and adopt, which is worse than a clear message.
- Passing on a third server's address (one server telling others where a server it knows moved) stays out: it would let a server change another server's entry. OL-027's hints enrol nothing and change no address.
- OL-026 moves to "Needs a real MOS node": what is left is seeing it on servers.

## D-066 Hints and removal suggestions inform; nothing joins or leaves by itself (OL-027)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **The rule.** Every link is still made by a pairing approved on both servers and removed by an administrator on the server that removes it. What this adds only saves typing and spreads the word.
- **Hints.** A new signed control request `links` (in the signed-only list, so the answer comes from the other server's root process) returns that server's links except the asker. The asking server offers a server linked there and not here, with the servers that know it, and the normal **Pair**: the pairing request with that key and address, and its code compared on that server. It leaves out itself, every key or node ID already linked, a node ID recorded as a signer under another key (D-041), and any address that is not a private literal. Asked only when an administrator chooses **Ask linked servers** (under Manage → Pairing, shown while pairing is open) or **Learn wake addresses** (just above the list of linked servers, shown whatever the pairing lock), both the sealed administrator action `link-hints`; the links themselves are not kept (only each server's Wake-on-LAN address from the same answer is, in `peer-macs.json`, D-071).
- **Removal suggestions.** `remove` takes `tell`; with it the server sends each remaining linked server a signed `removal-notice` naming the removed server. A receiver stores it only about a server linked there that is not itself, at most 32 in `link-suggestions.json` (root only, mode 600), one per sender and server, and records `removal-suggested` (subject: the removed key, detail: the sender's key). **Dismiss** (`suggestion-dismiss`) records `removal-dismissed`; **Remove link** is the normal removal and drops the suggestion. Read-only on the console: `nodecontrol-ctl suggestions` (`GET /suggestions` on the local socket, main process).
- **The page.** The box that sends notices is off by default, so the existing Remove link and its confirmation are unchanged unless it is ticked; with it, the confirmation says the others are told and the outcome says how many took the notice.
- **Not built:** joining two existing groups in one step (two-step trust, which one wrong or taken-over server would turn into enrolment across the group), and passing on a third server's address change.
- No existing test changed.

## D-067 Placement tags and workload rules only refuse (F-09)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **Tags.** At most 16 per server, each lower-case letters, digits and `-`, at most 24 characters. Set only through the sealed administrator session on that server (`tags-set`), stored in `tags.json` in the state folder (root only), recorded as `tags-changed`.
- **Rules.** For a workload on the server that owns it: `needs` and `avoid`, the same tag format, never the same tag in both; stored in `workload-rules.json` beside the move profiles, not in them, so the profile format does not change; set with `rule-set`, recorded as `rule-changed` (subject `kind/name`). An empty rule removes it. At most 256 workloads with rules.
- **Where the check runs.** The move plan (the destination's signed plan answer now carries its tags; the plan shows "The destination meets the workload's placement rule" and is not ready when it fails), the source's `preview`, and the start of a new move before the move intent is recorded or anything is fenced. A move already under way is finished whatever the rule says now. A signed control request `tags` (signed-only) gives the destination's tags; a destination that does not answer it, or an older version, counts as "not met" and the reason says so.
- **Evacuation.** A workload whose rule the destination does not meet stays where it is; the others are checked and moved as before; the task ends with "Finished with N workload(s) not moved: name (reason); …".
- **The page.** A **Placement tags** card under Manage → Moves for this server's tags and its workloads' rules, the tags of each linked server, and in the automatic move list each excluded destination stays, greyed, with the reason. The page reads `GET /placement` on the local socket (also `nodecontrol-ctl placement`), which asks each linked server for its tags with signed requests. Rules are shown in the move list only for this server's own workloads; for a workload on another server the plan's check still shows it.
- **Departure from the plan:** the plan put tags in the metrics hardware facts for display. They are not there: the metrics facts come from the network process, which does not read the state folder; the page reads them through the local root route instead.
- **Changed 2026-12-10 (CANDFIX round 2, R-03, R-11):** a placement read observes every linked server once (1.5 seconds at most), then asks only those that answer for their tags, all within 3 seconds; before, each server's check observed all of them again, and one server that was off used up the time so every server read "not reported". When a read fails the page keeps the last answer and says when it was read. **Changed 2026-12-10 (CANDFIX round 3):** with the network process separate (the default), the main process stopped waiting for its observation after 1.5 seconds while the observation waited up to 3 seconds for a server that is off, so every server still read "not reported"; the main process now tells the network process how long it still waits, and the observation answers with what it has just before then. A server that has not answered still reads "not reported" and never meets a rule.
- **A rule never** starts, stops or moves anything, never widens what a move profile allows, and does not touch fences, epochs or the start gate. Pair rules ("keep together", "never together") are not built: they need a view of the whole group when deciding, which is how rules silently blocked maintenance in Proxmox.
- No existing test changed when this was first built; the changes noted above came with their own test changes.

## D-068 Per-workload usage from control groups; a suggestion is advice (F-10)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **Reading.** The root process (`internal/usage`) reads `cpu.stat` (`usage_usec`) and `memory.current` of each workload's cgroup v2 group every 10 seconds, at the paths the move plan uses (D-045): `lxc.payload.<name>` or `lxc.payload/<name>` for a running LXC container; `docker/<id>` or `system.slice/docker-<id>.scope` for each container, summed under its Compose project when MOS made it (project label `compose_<name>`), otherwise listed by container name. The list of workloads is read each minute: running LXC containers from MOS's inventory, containers from a fixed, read-only `docker ps`, which is run only when MOS lists running containers.
- **Never a guess.** A group that is missing or unreadable gives no figure ("—"), never zero. CPU is a rate in cores between two readings; the first reading and one after the counter goes back (a restart) give none.
- **Where it goes.** `workload_usage` in the metrics answer (at most 256 entries), so the Node view's workload list gets CPU and memory columns, for linked servers too. A peer's list is bounded and cleaned; a server on an older version sends none. No per-workload history (memory cost) and no per-workload disk use.
- **Later the same day (item 12):** `control/suggest_test.go`, added with this decision, raced with a server's task store opening on its pool; it now makes one plan and waits for the store before it compares the pool, as `plan_test.go` does. Only this new test changed.
- **Suggestions.** The move plan asks every other linked server the same signed, read-only `plan-facts` question it asks the chosen destination (5 seconds), and ranks the servers that pass every check (and the placement rule, D-067, and have the published ports free) by free memory after the move, then free pool space after the move. It names the one it would pick, with why, and each server left out with the reason. The plan's destination, checks and readiness do not change; the administrator still picks; nothing moves by itself.
- No existing test changed.

## D-069 Remote maintenance: three fixed actions, each allowed on the receiving server (OL-057)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **Actions.** A fixed list, each a named request, never free text: **update MOS NodeControl** (MOS's own `POST /api/v1/mos/plugins/updatecheck`, then `POST /api/v1/mos/plugins/update` with `plugin: nodecontrol`; mos-api `src/routes/plugins.routes.js` L467 and L523), **restart** and **shut down** (MOS's own `POST /api/v1/system/power/reboot|shutdown`; `src/routes/system.routes.js` L1050 and L1106), so MOS stops workloads and pools in its own order.
- **Not built: a remote MOS system update.** MOS can install a version this plugin then refuses to start on (OL-038), the server would drop out of the cluster with no remote way back, and what MOS's `updateos` does when it fails halfway is not known. The Versions section covers it on each server's own MOS page.
- **Allowed on the receiver.** Off by default; an administrator on the receiving server turns each action on (Manage → This server; sealed action `remote-allow`; `remote-maintenance.json`, root only; recorded as `remote-allowed`). The receiver needs workload controls on, because the MOS call uses the administrator session they hold in memory.
- **Requests.** Signed-only (D-041) `maintenance-ticket` returns a single-use number (16 random bytes) bound to that sender and valid 60 seconds, at most 16 open; `maintenance` carries it with the action, the running-workload count the sender's page showed and, for an update, the version. The sender sends one action to one server at a time (sealed action `remote-send`).
- **Checks on the receiver before it acts:** the action is allowed; workload controls are on; no move unfinished in its ownership record; no task queued or running; the running-workload count equals its own (MOS's inventory, any kind); for a restart, its MOS version is in its supported list (the general control check already refuses every request on an unsupported MOS; this check stays as a second line); for an update, MOS's update check lists `nodecontrol` with exactly that version available and not installed.
- **Then:** the receiver answers, records `remote-received`, waits 10 seconds so the answer and the records get out, and calls MOS; the hand-over or its failure is recorded too. The sender records `remote-sent` with the outcome. The page asks twice, naming the server and, for each action, how many workloads run there.
- **Changed 2026-12-09 (M-01, M-08, CANDFIX F4):** the receiver also refuses while MOS works on any LXC container (its list's `active_operation`, or `mos-api_cli lxc:backup|lxc:snapshot`), while a move to it is receiving its archive (an `.incoming` file in `transfers/`), and while an action it accepted is still waiting; one accepted action at a time. After the 10 seconds it runs every check again and records "not carried out: …" when one fails. It waits at most 4 seconds for MOS's update check before answering (a slower check is made again before the update, and the answer says so); the sender waits at most 8 seconds, inside the page's 9, and records "sent, no answer: it may still be carried out" when no answer came; the receiver refuses when the sender stopped waiting. At most 2 open tickets per sender (16 in all). The page keeps that server's buttons off for two minutes after "accepted".
- **Changed 2026-12-10 (CANDFIX round 2, R-01, R-02):** "a move to this server is receiving its data" is decided in memory, not from `.incoming` files, which stay after every move (OL-073) and so refused every later action: a remote action is refused while any move step or other workload change runs here (they all hold the same lock). After the wait, and after MOS's update check, which can be slow, the quick checks (that lock, unfinished moves, tasks, MOS working on a container) are made once more right before MOS is asked. An update check that runs out of time after the wait is recorded as that, not as the sender having stopped waiting. **Changed 2026-12-10 (CANDFIX round 3):** in that last check the runtime lock is tested last as well as first, after MOS's container list, so a move to this server that starts while MOS answers is seen; whether the action is allowed and whether workload controls are on are read again after MOS's update check. The answers name the action as a thing ("a restart").
- **Departure from the plan:** the setting sits under Manage → This server as planned; the send controls are a block under Manage → Linked servers, not buttons in each row, so the existing rows and their tests stay unchanged.
- No existing test changed when this was first built; the changes noted above came with their own test changes.

## D-070 The rolling update is a checklist in the browser; the update goes through MOS (F-03 phases 2 and 3)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **What it is.** A **Rolling update** card on the Cluster view (with two or more servers), driven by the page with existing actions: for each server behind, in name order, (1) optionally evacuate it with the existing evacuation (Manage → Moves), (2) update it with item 9's remote action when that server allows it, otherwise in MOS on that server, (3) wait until it answers with the new version and reports healthy, (4) optionally move its workloads back, (5) **Next server**, disabled until (3) holds.
- **Where the plan lives.** In the browser's local storage (`nodecontrol.rolling`), never on a server, so no server holds a plan for others; another browser does not see it. A damaged entry is dropped; a checklist made for another target version is not shown.
- **Target.** Always this server's own MOS NodeControl version: no release check on the internet. Phase 3's remote self-update is item 9's action (D-069), which MOS's own plugin update carries out.
- **Departure from the plan:** steps (1) and (4) point to Manage → Moves instead of starting the evacuation from the card: an evacuation needs the destination chosen and its own preview, which the Moves section already does with its checks.
- No existing test changed.

## D-071 Wake-on-LAN: the MAC address comes from the server itself; one packet, from the network process (F-08)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **Restart and shutdown** are item 9's actions (D-069). This decision is Wake-on-LAN.
- **The MAC address.** Each server reports the MAC address of its cluster interface (the interface holding its cluster address, read from `/sys/class/net`) to its linked servers only inside the signed `links` answer (D-066): never in metrics, logs, exports or the Activity view. The asking root process keeps the last one per linked server in `peer-macs.json` (root only); servers no longer linked are dropped at the next write. It is refreshed whenever an administrator asks for link hints. A server must have answered once with this version for its address to be known. **Changed 2026-12-09 (M-10, CANDFIX F7):** the hourly refresh is removed, so nothing asks linked servers on a timer, as D-066 and D-021 say; the address is learned only when an administrator chooses **Ask linked servers** while that server answers, and **Wake** without a learned address says to do that. **Changed 2026-12-10 (CANDFIX round 2, R-04):** **Ask linked servers** sits under Manage → Pairing and is hidden while pairing is locked, the recommended state, so the addresses could not be learned then. A **Learn wake addresses** action just above the list of linked servers runs the same signed `links` request and is shown whatever the pairing lock; **Wake**'s message names it. Still only when an administrator acts.
- **Waking.** An administrator clicks **Wake** (sealed action `wake`) for a linked server that has not answered for at least a minute (from the network side's observation; never seen since start counts as long). The root process asks the network process (`POST /wake` on the network channel, a MAC address only) to send one magic packet to the cluster interface's IPv4 broadcast address, UDP port 9, from an ordinary socket with `SO_BROADCAST` (no new right, nothing listens). At most one packet every 30 seconds per server. Recorded as `wake-sent` without the MAC address.
- **What the page says:** "Wake packet sent", never "woken", until the server answers. Waking starts no workload by itself; MOS's own autostart and the start gate apply as at any boot.
- No existing test changed when this was first built; the changes noted above came with their own test changes.

## D-072 Standby copies and Recover here are not built: one start path has no gate (F-02)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit when MOS offers a start gate for Docker.

- **The condition.** The plan built F-02 only if the boot-time start check could be made sound against MOS's own start paths. It holds for LXC (the pre-start hook runs before every start) and for starts of Compose projects that go through MOS NodeControl (the permission-file bind).
- **The path it does not hold for:** Docker's own restart policies when the Docker daemon starts after an unclean shutdown, and the MOS Docker watchdog starting or rebuilding child containers. The permission file is still present after a power cut, so Docker starts the container before MOS starts plugins and before the agent can ask the holder whether a recovery happened. Removing the file after every start would make ordinary crash restarts and starts from MOS's Docker page fail.
- **So:** a design note, `docs/proposals/F-02-standby-design-note.md`, with the design that would have been built and what a later one needs (a start gate MOS itself provides, the MOS boot order). No code, no tests. Moves and evacuation stay the supported way before planned downtime.

## D-073 Deploying one Compose project to several servers (F-12)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **Each copy is its own workload with its own owner.** MOS NodeControl does not keep the copies in step afterwards and never moves one onto another; a later move of one copy is an ordinary move.
- **On the receiver:** off until a signed-in MOS administrator there ticks **Allow linked servers to deploy Compose projects here** (`deploy-allowed.json`, root only); workload controls must be on. A name in use as a MOS Compose project, a MOS template, or a move profile here is refused. The project is created with MOS's own `POST /api/v1/docker/mos/compose/stacks` (the adapter's `SetStack`, with automatic updates off and no boot autostart), so MOS stays the source of truth.
- **Start only if asked.** MOS's create always pulls the images and starts the project (mos-api `src/services/dockercompose.service.js` L833, L942-L949); there is no create-without-start. When no start was asked for, the receiver stops the project through MOS right after. Departure from the plan's wording ("starts it only if the administrator asked"): the project runs for the moment between MOS's create and the stop; the page and OPERATOR.md say so.
- **Size: 16 KiB, not 64 KiB.** The page's sealed request to its own agent is at most 32 KiB (an existing limit kept unchanged), and the definition is sent inside it as JSON. Departure from the plan's 64 KiB, recorded here.
- **Changed 2026-12-09 (C-03, M-06, CANDFIX F3):** the name is `^[a-z0-9][a-z0-9_-]{1,62}$` (MOS's Compose project is the folder `compose_<name>` folded to lower case, so a name with capitals or a dot could reach another project); a top-level `name:` is refused, also quoted or after a byte order mark; a name in use is matched without regard to case and also as `compose_<name>`. Refusals that need nothing from MOS (off, name, definition, workload controls off) come before the request record and are recorded at most once an hour per sending server and reason; the others are kept in the request record as before.
- **Changed 2026-12-10 (CANDFIX round 2, R-05):** YAML can write the key `name` in many ways a text search does not see (an indented or `{…}` top level, `?`, tags, anchors, escapes, merge keys, other line breaks), and there is no YAML library to ask. So only one top-level shape is accepted, here and for moves (`compose_plan.py` `no_project_name`), and on the page: every line that starts at column 0 is a plain key (`[a-z][a-z0-9_-]*` or `x-…`) other than `name`, followed by a colon and a space or the line end; a `---` only before the first key; LF or CRLF line ends only. A file in another form is refused with a message that says how to write it.
- **Once per request.** Each server gets its own signed `deploy` request with a fresh request ID; the receiver keeps the last 256 IDs and their answers in `deploy-requests.json` and answers a repeat from the record.
- **In the background.** MOS answers only after downloading images, and the page's call through MOS ends after 10 seconds, so the sending agent sends to one server after another in the background (one deploy at a time) and the page reads progress with `nodecontrol-ctl deploy` (root route `GET /deploy`). A server that gives no answer may still have created the project: the page says to look there before sending again.
- **No secrets travel:** no `.env` and no other file; recorded as `deploy-allowed`, `deploy-sent` and `deploy-received` without the definition.
- No existing test changed when this was first built; the changes noted above came with their own test changes.

## D-074 The cluster terminal runs named read-only commands only (OL-056)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation; revisit after lab results.

- **Threat model first** (`docs/THREAT-MODEL.md`, a table row and a dated entry). Free-form commands are not built: a command typed on one server and run as root on another would make every linked server's administrator, and anyone who takes over one server's root process, root on all of them, which no signature can fix; run unprivileged, most useful commands would fail.
- **The commands:** `status`, `versions`, `uptime`, `memory`, `pools`, `disks`, `workloads`, `tasks`, `log`. Each name maps on the receiving server to Go code that reads what the agent already reads (its own node report, `/proc/uptime`, the disk health answer, MOS's workload list, the task store, the newest 20 activity entries). No shell, no program, no path, no argument.
- **On the receiver:** off until a signed-in MOS administrator there ticks **Allow linked servers to run read-only commands here** (`terminal-allowed.json`, root only). Signed request `terminal`, at most one a second from each sender (refused with 429 otherwise), output plain text without control characters, at most 4 KiB. Recorded as `terminal-received` with the command name.
- **On the sender:** the sealed action `terminal` sends one command to one linked server or to all at once (6-second limit, inside MOS's 10-second limit for the page's call) and returns each server's answer or error under its node ID; recorded as `terminal-sent` per server. The page panel (Manage → Linked servers) has a command list and a server list, no text field, and keeps the last five runs in memory only.
- No existing test changed.

## D-075 No witness device: a vote without automatic failover decides nothing (F-11)

Chosen by the FEATURES build agent on 2026-12-08 under the maintainer's delegation, as the plan asked; revisit only if automatic failover is ever chosen.

- A witness only gives a two-server group a third vote. Votes matter only for automatic failover, which D-024 and the main rule rule out: every move and every recovery is started and confirmed by an administrator.
- So a design note, `docs/proposals/F-11-witness-design-note.md`, records what a later design would need (a vote-only agent, fencing without the lost server's help, quorum loss behaviour, epochs, tests on three machines). No code, no tests.


## D-076 An introduced server confirms its own node ID before it is recorded

Chosen by the HARDENING build agent on 2026-12-09; the maintainer chose this option on 2026-12-09.

- **Why:** node IDs are random, not derived from keys, so an introduction's node ID was the introducer's word. A node ID is tied for good to the first key it is enrolled with (D-041), so it must not be tied on someone else's word.
- **Check:** before an introduced key that is not yet enrolled is added, the receiver fetches `/v1/pair/hello` from the introduced address over TLS pinned to the introduced key. The certificate's name and the signed announcement must give the introduced node ID, and the announcement the introduced address. Refused as well: an address that belongs to a server already linked here, and a node ID that discovery has heard announced with another key. Refused introductions answer `409 unconfirmed`, are shown on the page and recorded as `introduction-refused` ("identity not confirmed"); nothing is written to `node-keys.json`.
- **Cost:** an introduced server that is off is not linked; the introducer retries as before, and pairing directly always works. The check takes at most 3 seconds, inside the introducer's 5.
- **Not chosen:** recording introduced keys without their node ID until they sign (larger change to the registry), or node IDs derived from keys (breaks every existing cluster).
- **Changed 2026-12-09 (M-07, CANDFIX F6):** in split mode (the default) the root helper now accepts the activity entry "introduction refused: identity not confirmed" from the network process, only with that kind; before, it dropped the entry and only the page's event list showed the refusal.
- No existing test changed when this was first built; the changes noted above came with their own test changes.

## D-077 The LXC start check keeps deciding after an uninstall, and names its container

Chosen by the HARDENING build agent on 2026-12-09 (platform review findings F1 and F2).

- **F1, uninstall.** MOS runs the plugin's `uninstall` function and then removes the package whatever that function answers (mos-api `src/services/plugins.service.js` L1496 to L1525: an error only raises a notice), so an uninstall cannot be refused. Leaving the start check calling a program that is gone stranded owned containers; removing the check would release fenced ones (D-006, DESIGN.md). So the check stays and keeps deciding: the agent keeps a copy of the decision program (`nodecontrold`) in `<state>/authority/`, root only, refreshed at start and after every adoption or activation, and the start check runs the installed program first, then the copy. With neither it refuses with a reason. Nothing is ever removed from a container's settings file by the plugin; `nodecontrold gates` lists the checks so an administrator can remove the line of an owned container by hand after uninstalling.
- **F2, copies.** LXC passes the container's name to hooks in `LXC_NAME` (lxc `src/lxc/start.c` L979 to L982). The start check now carries the container name, and `may-start` refuses when `LXC_NAME` differs. MOS's restore under a new name and its clone copy the settings file with the hook line and change only `lxc.uts.name` and the rootfs path (mos-api `src/services/lxc.service.js` L2802 to L2825, L3325 to L3340), so a copy is refused. A rename in MOS is refused too, until the old name is given back: tighter, never looser.
- **Upgrade.** Checks written by 0.9.20 and earlier (`exec /usr/bin/nodecontrold may-start <id>`) are rewritten by the agent at start, with the name from the move profile when there is one; the runtime helper rewrites one it meets. A check whose content the plugin did not write is left alone and refused by the helper ("existing hook differs"). `may-start` still accepts the old one-argument form, so a container started at boot before the agent rewrote its check is decided exactly as before.
- **One milestone, not two.** F1 and F2 change the same script; doing them apart would rewrite every check twice. Delivered together as HARDENING H2.
- No existing assertion was weakened; `tests/runtime_test.py` gained checks of the new script.
- **Changed 2026-12-09 (candidate review C-01, CANDFIX F1): the script compares the name, not the program.** The first form passed the name to `may-start` as a second argument. 0.9.20's program accepts exactly one, so after going back to 0.9.20 every gated container, owned ones included, refused to start. The script now compares `LXC_NAME` with the name itself, before it runs any program, and calls `may-start <id>` as 0.9.20 did: the name binding is the same under every version, and going back keeps owned containers starting. The agent and the runtime helper rewrite the two-argument form of development builds as they rewrite 0.9.20's, keeping the name it carries. `may-start` still accepts two arguments for a check not yet rewritten. The state folder on `/boot` is refused for LXC steps (review P-01): MOS takes the execute bit off `/boot` at every boot.

## D-078 LXC move steps are refused while MOS works on the container

Chosen by the HARDENING build agent on 2026-12-09 (platform review B3, F3).

- **What MOS shows:** an in-memory mark per container while MOS backs it up, restores it, snapshots it or clones it; `GET /lxc/containers` shows it as `active_operation`, and MOS's own start and stop refuse meanwhile (mos-api `src/services/lxc.service.js` L48, L373 to L390, L458 to L494). MOS's command-line tool runs the same code in its own process (mos-rootfs `usr/local/bin/mos-api_cli` L184 to L224), so a backup started there is not in the API's list.
- **Check:** before `source-check`, `adopt`, `quarantine`, `target-check` and `activate` of an LXC container, the main process looks for `mos-api_cli lxc:backup|lxc:snapshot <name>` in `/proc/*/cmdline`, then reads `active_operation` through the MOS session. Either one refuses the step, naming the operation; it never waits and never overrides. Without the session, or with an answer it cannot read, it refuses as well: LXC moves now need the session, as Compose moves already did through `CheckStack`.
- **Limit:** a MOS operation that starts after the check and before the step runs is not seen (a window of under a second); the start check and the renamed settings file still keep the container from running twice. MOS's snapshot from its page also stops the container before `lxc-snapshot` and starts it after (mos-api `lxc.service.js` `createSnapshot`); that stop and the gaps between its commands name no tool, so a move step can begin there, and MOS's snapshot then fails; never two copies (CANDFIX round 2, R-07). The read-only `lxc-snapshot -n <name> -L`, which MOS runs to list snapshots, counts as busy too: short refusals, failing closed.
- **Changed 2026-12-09 (M-02, M-03, M-04, CANDFIX F5):** an `lxc-snapshot` or `lxc-copy` command line that names the container (`-n`, `--name`, and for a copy `-N`, `--newname`) refuses the step too: MOS's `createSnapshot` from its page sets no `active_operation`. The source check runs again right before the fence is recorded, so a refusal comes while the container still runs and is still owned on the source, not inside quarantine. When the main inventory session is locked, the workload-controls session is asked; with neither, `activate` says that the destination owns the container and does not start it yet, that it stays stopped on both servers, and to resume the move on the source (a resume repeats the commit, which the ledger accepts again).
- No existing test changed when this was first built; the changes noted above came with their own test changes.

## D-079 Notice priorities follow what MOS forwards

Chosen by the HARDENING build agent on 2026-12-09 (platform review B5). mos-notify passes `normal`, `warning` and `alert` to providers when the user chose no levels (mos-notify `main.go` `levelAllowed`, pinned commit in `references/`), and the `notify` wrapper documents the same three. A failed task is `alert`; a started alert is `warning`; its end, a finished task, a pairing request and the test notice are `normal`. MOS's API validator lists `high|normal|low` (platform review Q7); the notifier is what decides delivery, so its set is used. To confirm on a server: a failed task reaches a configured provider. No existing test changed.

## D-080 Python 3 is checked, not installed; Compose stack names must be lower case

Chosen by the HARDENING build agent on 2026-12-09 (platform review D4, D3).

- **Python 3 (D4).** MOS's rootfs lists `yq` but not `python3` (mos-rootfs `chroot-script.sh` L22 to L27); Debian's `yq` depends on Python 3, which is how it is on MOS 0.6.4 (inferred from Debian packaging, to confirm on a server). The handoff forbids new dependencies, so it is not added to `packages`. Instead: `functions` warns in `pre_install`, `install` and `mos_start` (warning only: refusing the install would also take away the start checks' decision program), the agent adds a health warning at start, and every helper call refuses first with a message naming `/usr/bin/python3`. Adding `python3-minimal` to `packages` is the maintainer's call: on a MOS that has Python it downloads nothing; on one that dropped it, it would be fetched at every boot.
- **Compose project name (D3).** MOS runs `docker-compose -f compose.yaml -f mos.override.yaml up -d` with the working folder `<appdata>/compose_<stack>` and no `-p` (mos-api `src/services/dockercompose.service.js` L733, L1566 to L1567); Compose then takes the project name from the folder, in lower case, or from a top-level `name:`. MOS accepts `[a-zA-Z0-9_-]` (L263 to L275). The plugin keeps `-p compose_<stack>` and now refuses a stack name that is not lower case (`compose_plan.project_name`, and again in the runtime helper) and a top-level `name:` in the source `compose.yaml`. So both always address the same project.
- **Upgrade.** Nothing to migrate: for a lower-case name the project is the same as before; a stack with capitals could not have been moved, because the plugin's own checks filter Docker's labels by the project name it passes, which Compose lower-cases or refuses (to confirm on a server: `docker-compose --version` and its answer to `-p compose_Test`).
- No existing assertion changed.

## D-081 Workload controls stay on per server; the page hands the session over again by itself

Chosen by the KEEPON build agent on 2026-12-11, at the maintainer's request: re-enabling workload controls by hand after every agent restart (each install, update or reboot) and every MOS login expiry was tedious.

- **What is saved:** one choice per server, in `workload-controls.json` in the state folder (root only, written atomically like `deploy-allowed.json`). A successful **Enable workload controls** saves "on"; **Lock workload controls** saves "off" (if the file cannot be rewritten it is removed, because a missing file reads as off). A missing or unreadable file means off, so a fresh install stays locked. Only the main (root) process reads or writes it; it is not copied to the network process's folder.
- **What it does not grant:** anything. No token, cookie or secret is stored, on the server or in the browser. While the agent holds no administrator session, every request that needs workload controls is refused exactly as before; `Authorized()`, the refusals, fences, start gates, authority epochs and move checks are unchanged. A linked server sees the choice in the control status (`controls_wanted`), and nothing else changes for it.
- **What it changes:** the page. When it is opened (and on its regular refresh, after it sees the agent restart or lose the session), with setup finished and no read session in the agent, it performs **Connect MOS session** by itself; if the saved choice is on and controls are off, it then enables them with no dialog, in a request marked automatic. One try per page load and one more per restart or lost session; never in a hidden tab, during first setup, over plain HTTP or while another action runs; a failure only shows the line "Workload controls are on for this server, but they wait for an administrator to open this page." The agent refuses an automatic enable while the saved choice is off, so Lock holds even against an old or altered page. The local status reports `workload_controls` (`wanted`, `session`, `unlocked`) for this. The Activity view shows an automatic enable as "Workload controls enabled · by itself, when an administrator opened the page" (detail `automatic`; older entries read as before).
- **Why the automatic hand-over is acceptable:** it hands over nothing that a click would not. The session is the one the administrator's browser already holds; it travels in the same single-use encrypted request, and the agent checks with MOS, for every request, that it belongs to an administrator, so a page opened by anyone else achieves nothing. The agent already runs as root on that server, and MOS refuses the plugin query route, which the page needs for everything, to non-administrators (D-064, to confirm on a server). The consent to let linked servers use the session was given when the administrator chose Enable, and the dialog now says that the choice is remembered until Lock. What is lost is the habit of a fresh click after each restart; that click proved only that an administrator had the page open, which the automatic hand-over still requires.
- **Limit:** after a reboot with nobody at the page, controls stay off until an administrator opens it. An API token for that case is OL-074, not built.
- No existing assertion changed. The manual dialog's wording changed.

## D-082 The page sends at most 6 requests a second and asks again after HTTP 429

Chosen by the LABFIX build agent on 2026-12-11, after lab finding F-2 on 0.9.21 (OL-076).

- **Limit:** MOS limits its whole API to 20 requests per second per client, in one middleware in front of every route (mos-api `src/index.js` L96 to L108: `windowMs` 1 s, `max` 20, keyed by address). Its own pages share that budget, so the page takes at most 6 starts in any second and leaves at least 14. Each start holds a slot for one second; waiting requests go in priority order: status, peers, workloads, metrics and an administrator's own action first, everything else (activity, storage, alerts, pairing, placement, history) after. A first load in the local test takes about 3 seconds (Cluster view, 20 requests) or about 4 (Manage, 27), instead of all in the first second.
- **HTTP 429:** a request is asked again at most twice, after 1 and then 1.5 seconds (MOS's window is one second); then a read shows its usual error. The same applies to an administrator's sealed action, because a 429 comes from MOS's limiter before any route runs, so the plugin never received it (the plugin query route itself answers only 200, 400 and 500, `src/routes/plugins.routes.js`), and the sealed request's challenge stays valid for a minute and is deleted only when used (`control/desktop.go`), so a resend is either its first use or refused. An action that still meets the limit says "MOS is busy; try again."
- **Not changed:** what any request asks for; the agent; the 5-second and 10-second polls.
- No existing assertion changed; the page tests' shared harness lifts the limit, and `page/tests/ratelimit.mjs` checks it.

## D-083 Saved move figures win over figures the plan works out

Chosen by the coordinating session and built by the F3FIX build agent on 2026-12-11, after lab finding F-3 on 0.9.22 (OL-077); approved by the maintainer ("Plan, prepare, build and implement the fix").

- **Rule:** when a server already holds a move profile for a workload (same kind and name), the Automatic plan and the Automatic move use the profile's saved memory, archive and unpacked-data figures, not the figures the plan works out from the workload's current size and memory. The agent replaces the figures the page sends with the saved ones before preparation, so it does not depend on the page. With no saved profile nothing changes.
- **Why:** the saved figures are what each server's administrator approved when the workload was first prepared there, on both servers, and preparation refuses a profile that differs from the saved one. Working out new figures for every move made a second Automatic move fail at its first step whenever the workload's size or memory had changed, or when the first move used figures typed in Advanced.
- **What stays:** the move-time limits are unchanged. The destination still refuses when the source's storage limits exceed its own and when the archive is longer than its limit; memory is still the reservation the destination's free-memory check uses. The refusal for a profile that differs stays for every real difference; its message now says whether the budgets (with both sets of figures) or the local settings differ.
- **Said in the plan:** a note that the figures are the saved ones, with what the plan measured now. When the data measured now (without the margin) is above the saved archive or unpacked-data limit, a refusing line names both figures and the way out, the existing **Move storage limits** action (Manage → Moves, on each server's own page; increase only). When the memory the plan works out is above the saved figure, a line says so without refusing; a saved memory figure cannot be raised yet (OL-078).
- Not tried on a MOS server.

## D-084 The local administrator may raise a saved memory figure

Built by the NEXT build agent on 2026-12-11, for OL-078.

- **Rule:** the action `increase-storage` takes an optional `memory_mib`. Absent or zero leaves the saved memory figure as it is, so older pages and `nodecontrol-ctl` callers keep working. A figure below the saved one is refused; the saved figure rounded up to whole MiB, as the page shows it, means unchanged. The upper bound is the same as elsewhere (2^30 MiB). Only the local administrator may use it; a linked server is refused as for the storage limits.
- **Why it is safe:** the figure sets no limit on the workload. It is what this server asks a destination's free-memory check for, and what a destination reserves while the workload is prepared there. A larger figure only makes that check stricter and reserves more. It can never be lowered through this action.
- **Both servers:** the figure is part of the profile both servers saved at preparation. Preparation already refuses a profile that differs, and names both sets of figures. The destination's move check now also refuses a source figure larger than its own, before anything stops, and says what to raise ("raise the saved memory figure on the destination to at least N MiB"), as it does for the storage limits.
- **In the plan:** more memory than saved stays a line that does not refuse. The saved figure is what the destination's check uses, the measured figure carries a margin, and refusing would block moves that work today. The line now says where to raise the figure, on both servers.
- **On the page:** the card is called **Move memory and storage limits** and has a memory field, shown and sent only when the agent reports the saved figure (`memory_mib` in the control profiles).
- Not tried on a MOS server.

## D-085 A destination deletes a received archive once its receipt exists

Built by the NEXT build agent on 2026-12-11, for OL-073.

- **Rule:** right after a successful `prepare` or `commit` step for a move to this server, the destination deletes every `transfers/<key>.incoming` whose `<key>.prepared` receipt is there too. The receipt is written first (synced, renamed and the folder synced by runtime.py), then the move record says prepared, then the deletion runs. Older leftovers go at the same point, only with their own receipt.
- **Why nothing needs the archive after the receipt:** runtime.py's `prepare` returns at once when the receipt exists, `activate` reads only the receipt and the unpacked data, and the move record skips preparation once it says prepared. A preparation that has to run again before the move record says prepared downloads the archive from the source again; the source keeps its archive until its retained data is removed, which needs the destination's confirmed activation.
- **How:** under the same lock every receive holds, so no archive of any key is being received meanwhile. Only regular files are deleted, by name within the pinned transfer folder, never through a link; a receipt that is not a regular file counts as missing; names that are not move keys are left alone. A failed deletion is logged and does not fail the move.
- Not tried on a MOS server.

## D-086 An LXC container's MOS snapshots go with the retained data at the fence

Built by the NEXT build agent on 2026-12-11, after a lab round on MOS servers with 0.9.23 (OL-070).

- **Seen:** MOS keeps a container's snapshots in `snaps/<name>/` inside its folder, each with a config that is a copy of the container's config at that moment and a full rootfs. A snapshot taken before the first preparation has no start check. After a move, the source's container folder still held such a snapshot: a startable copy outside the fence.
- **Rule:** the fence (runtime.py `quarantine`) moves `snaps/` into the retained data as `<key>.snaps`, in the transfer folder on the same pool, with the same exclusive rename by descriptor that moves the rootfs, after the rootfs. It is safe to repeat: after a crash the move resumes and finishes the step. If a new `snaps` folder appears after the snapshots were kept, the fence refuses and asks for an inspection. Afterwards nothing remains in LXC's folder for that name that could start without the start check.
- **Refused before anything stops:** a link or a file named `snaps` (the source check, and the plan as a refusing line). Nothing is followed.
- **Deleted only by the operator:** **Permanently delete retained source data** deletes `<key>.snaps` with the rest of the retained data, with the same no-link, same-filesystem removal.
- **No way back by itself:** the fence is one-way in this code: a move that stops after the fence is resumed, never undone, and a move refused before the fence changes nothing (the snapshots stay in place). When the container later moves back, the old snapshots stay with the first move's retained data; the operator decides whether to restore one by hand. Snapshots do not travel to the destination.
- **Said:** the plan has a line with the number of snapshots, that they do not move, where they go and that removing the retained data deletes them; the move check says the same. Both count the folders in `snaps` by descriptor without following links.
- **Not covered:** MOS backups kept in a backup folder outside the container's folder (OL-070 stays open for those).
- Not tried on a MOS server.

## D-087 A saved LXC template takes new MOS notes; any other change still refuses

- **Problem (lab finding F-5, OL-067):** editing a container's description in MOS changes one comment line in its config. The next preparation compared the whole saved template with the new one, refused with "existing template differs", and the container could never move again.
- **Rule:** `runtime/provision.py` compares a saved template with the new one without their note lines (`NOTES`: description and web link). Only a line written as provision writes a note counts as one (`#key=value`, the key in `NOTES`, the value valid for it). When the rest is byte for byte the same, the saved template is replaced by the new one, with the current notes, validated exactly as when they first crossed. Both sides do this: the source, and a destination that kept a template from an earlier move.
- **Unchanged:** any other difference refuses as before. The refusal now names the kind of setting line that differs, never its value.
- **Said before Move:** the plan compares the container's configuration with the saved template (setting lines only; comments, the rootfs path, the name and the start check left out) and shows a refusing line that names the setting lines that differ and what to do.
- **Open:** a container's memory limit, or any other carried setting, changed in MOS after the first preparation still blocks every later move. The operator must set it back. Not tried on a MOS server.

## D-088 A Compose project moves again from its new owner and back to a former owner

- **Problem (lab finding F-4, OL-080):** preparation rewrites `compose.yaml` as the plugin's JSON. On the new owner the plugin's own top-level check refused that form, so the project could never move again. Behind it: the plan used this server's own Compose identity instead of the saved one (so the permission mount looked like an ordinary bind), a former owner refused any move record other than none, and a bind project's data folder differs between servers.
- **Rule 1, the JSON form:** `compose_plan.py` accepts a JSON `compose.yaml` only when a strict parse (repeated keys refused) written back the way `deployment()` writes it gives the same bytes, the top level is exactly `services` and `volumes`, and every service, port and mount holds only the keys `deployment()` writes. Quoted keys would otherwise get past the text checks for `name`, `environment`, `include` and `build`. Every other check (no `$`, no environment or build settings, `project_spec`) still runs.
- **Rule 2, identity and folder:** the plan and preparation use the saved profile's workload identity and saved data folder. The folder is filled in when it is not the plugin's own folder for the workload (`nodecontrol-apps/<workload ID>`), which `compose_plan.py` uses when none is given. Passing that default folder explicitly is the same as leaving the field empty.
- **Rule 3, the proof a former owner needs** (`formerOwner` in `compose.go`), all from its own records: its move record for this workload is a finished move (transferred or cleaned) whose grant names this server as the source; its saved profile has the same workload identity and name; MOS here still has the stopped project, byte for byte the definition prepared now; that definition equals the template this server saved; and no permission file exists. The destination's data folder is its own saved one. A peer's word is never taken as proof. The runtime's target check, the authority epoch (each new grant must be higher), the fence and the start gate are unchanged.
- **Still refused:** an unfinished move (relinquished without confirmation), a server that is still the owner, a stack changed in MOS since, a server with a stack of that name it never moved, and any server where MOS no longer has the stopped project.
- Not tried on a MOS server.

## D-089 The archive's address-space cap starts after preparation's Docker commands

- **Problem (OL-081):** one Compose move stopped at the destination's preparation with "docker operation failed with status 2". For "prepare" only, the helper capped its address space at 1 GiB before it did anything (`main()`), and each command it started inherited the cap: `docker-compose config`, `docker image inspect`, `docker volume ls`, `docker volume inspect`, `docker ps`, `docker inspect`, `docker-compose down`. A Go program reserves a large address space when it starts. Under 1 GiB the Docker client (29.10.1, built with Go 1.26) died with "fatal error: out of memory" or "pthread_create failed" and exit status 2 in 7 to 9 runs in 100 on a MOS 0.6.4 server; without the cap, never.
- **What the cap is for:** the received archive comes from another server. The cap bounds the memory of everything that reads it: the archive checker and the decompressor (which also set it for themselves, `restrict_archive_worker`), tar, and the helper while they run.
- **Rule:** `prepare` calls `limit_address_space()` directly before `unpack`, after its last Docker or Compose command. Nothing that reads the archive runs before that call. After it, preparation starts no Go program: only the archive checker, the decompressor, tar and `sync`, and the helper's own checks and writes.
- **Nothing new is uncapped:** the move check (`target_check`) has always run the same Compose and Docker commands on the same received definition without a cap, before every preparation. The received definition is also checked by `compose_plan.py` before any command reads it.
- **Not chosen:** a larger cap for the whole preparation. The address space a Go program needs changes with the Go version and the number of processors, so any figure would fail again later.
- **Unchanged:** every check, fence and refusal of preparation, and the order of its steps. A preparation that fails is resumed as before.
- On MOS servers with a build of this change (2026-12-12): 32 Compose moves and 2 LXC moves, none stopped (OL-081).

## D-090 A start that failed on a taken port: one more fixed class, from the end of Docker's error text (OL-064)

- **Problem:** on a MOS server (2026-12-16) a Compose project was moved to a server where another container held its published port. The start failed there, and the plugin reported "the reason is not one the plugin recognises (reason: unknown)". Docker's own record named the cause. The plan had named the port before the move.
- **Rule:** one more class, `port` ("a port it publishes is already in use on this server"). It is given when Docker created a project container, never started it (status `created`), and the container's error text ends with "port is already allocated" or "address already in use".
- **This changes one sentence of D-049** ("No Docker or Compose text is read"). The helper now reads one text field of Docker's state. It compares only the end of that text with two fixed endings. It keeps nothing of the text and reports nothing of it: what crosses the helper boundary is still the class word and fixed words.
- **Why only the end, and only for `created`:** a command or a name can appear inside Docker's error text (for example a command that was not found). With the end compared, and a container that ran excluded, such a name cannot choose the class.
- **Not chosen here:** refusing the move when a port is in use. That is D-091.
- **Known limit:** Docker keeps a container's earlier status when a later start fails. A container that ran before, stopped, and then fails on a taken port has status `exited`, and gets the class `exited`. Widening the rule to that case was not chosen: it would let more of Docker's text decide the class.
- **Unchanged:** every step of the move, every check and every refusal. Tried on a MOS server: the failure and the Resume after the port was freed, on the release before this class; the class itself only in local tests.

## D-091 A published port that is certainly held on the destination stops the move (OL-064)

Chosen by the build agent on 2026-12-16, on the maintainer's word that such design calls are the agent's to make with defaults that keep the main rule. Revisit after results from MOS servers.

- **Problem:** the plan named a published port that was in use on the destination, and the move could be made all the same. It then stopped at the start on the destination, after ownership had passed, and the project was not complete on any server until the port was freed and the move resumed (seen on MOS servers, 2026-12-16).
- **Rule:** the destination's placement check refuses a Compose project when Docker certainly cannot bind one of its published ports there. "Certainly" means: the port is TCP, an IPv4 socket listens on that port number on the destination, and one of these holds: the listener is on all addresses; the project names all addresses (`0.0.0.0`); the project names one address and the listener is on that address.
- **A port published with no address** goes to the address Docker is set to use by default, and that setting cannot be read here. So for such a port only a listener on all addresses counts; a listener on one address stays a note.
- **Where it applies:** in `migration.Evaluate`, in the two checks made before the source stops anything: the plan, and the destination's check at the start of a move (also the check an evacuation makes for each workload). The plan shows it as a failed check ("The ports the project publishes are free on the destination"), so Move is not offered. A move asked for all the same, from an older page, another server or the command line, is refused there ("placement refused: published port in use on the destination: tcp/…"), and the project keeps running on the source.
- **Where it does not apply:** the destination's second check, when the data arrives. The source is fenced and stopped by then. A refusal there would leave the project stopped for a port that may be free again at the start, and a wrong refusal would stop a move that works. A port taken that late is left to the start, which names it (D-090). This holds for Resume of an interrupted move too.
- **An evacuation** treats it as every other failed placement check: the preview names the project and the port, and the evacuation does not start until the port is free or the project is left out. It does not skip the one project and move the rest; only a placement rule does that (D-067). By reading the code; no test of its own.
- **What is not judged, and stays a note in the plan as before:** a UDP port, a port published on an IPv6 address, a listener on IPv6 only, a listener on another IPv4 address than the one the project names, and a listener on one address when the project names none. Whether those collide depends on socket options and on Docker's settings, which cannot be read. A refusal there could stop moves that work.
- **Where the facts come from:** the listening sockets from `/proc/net/tcp` on the destination, read by the agent at the moment of the check. The published ports from the project's definition: for the move, the definition registered on the destination, read by the helper (`published` in its answer to the destination check); for the plan, which comes before that registration, the definition the source sent. Both read the ports entry by entry in the same way, and an entry of another form is left out. Neither list leaves the destination; the refusal names only the project's own port numbers.
- **Limits:**
  - A port taken after the first check and before the start still fails at the start, with the reason `port` (D-090).
  - Two projects prepared on one destination with the same port both pass; the second fails at its start. The ports of prepared projects are not held for them, as memory and names are.
  - Where Docker's userland proxy is off, a port held by another container has no listening socket, and the check does not see it. On an old Docker in that mode, the project's own port would not need a socket either, and the check could refuse where the start would work. Not seen; which mode MOS sets was not checked.
  - The plan reads the definition the source sent; the move reads the one registered on the destination with that server's own additions. If they differ in ports, the plan and the move can answer differently. The move's answer comes before anything stops.
  - An address read from `/proc/net/tcp` on a machine with the other byte order could miss a collision; a listener on all addresses reads the same either way.
- **With an older version on the other server:** an older destination does not make the check; the plan keeps its note. An older source asking a newer destination gets the refusal as text, at the first check.
- **Unchanged:** every step of the move, every other check, every fence. The check only adds a refusal, and it comes before anything is stopped.
- Reviewed independently by reading (2026-12-16): no weakened check found; the second check after the fence, the port with no address and the reading entry by entry were changed after it.
- Not tried on a MOS server.

## D-092 A failed move that only needs Resume is marked by the page, not by a new task state (OL-085)

Chosen by the build agent on 2026-12-18, on the maintainer's word that such design calls are the agent's to make with defaults that keep the main rule.

- **Problem:** a move that stops after the source fenced the workload, or after ownership passed to the destination, ends its task as "failed". The move is not lost: **Resume interrupted move** on the source finishes it, and the task's text says so. The Tasks list showed a plain "Failed" (seen on MOS servers, 2026-12-16).
- **Rule:** the page shows such a task as "Stopped – needs Resume" in the Tasks list, and its detail adds where to press Resume (Manage → Moves on that server). A task gets the mark when it failed and it is the newest task on that server about a move the same server lists under **Moves to resume** (a destination, not the owner, phase neither `transferred` nor `cleaned`). "About" means: a move whose request named that move record's ID; an automatic move of the same kind and name; an evacuation to the same destination. A task with a destination is about a move only when the destinations agree.
- **Why the newest task only:** while a move waits for Resume, every later move of it is a Resume. A later task that is queued or running is the Resume under way, so nothing is marked; a later one that failed is the one now waiting. An earlier task that failed before the fence (nothing stopped) is not marked because of a later interruption.
- **Where the facts come from:** what the page already reads from the chosen server, together: its moves (the `status` answer) and its task list. No new request, no polling, nothing stored on the page.
- **One added field:** a move names its workload only by the ID of its move record, so a task's list entry and detail now carry that ID as `workload_id` when the request has one shaped like an ID (`tasks.named`). The field is optional and left out when empty. An older page ignores it; a newer page reading an older server gets no `workload_id`, gives no mark for a plain move, and shows "Failed" as before. An automatic move and an evacuation are matched with fields older servers already send.
- **Not chosen:** a new task state such as `needs-resume`. Older pages show an unknown state as its raw word, an older server relaying the list would pass it through, the notice to MOS and the task worker test `failed` by name, and the state would need to change back when the move is resumed by another task. A stored mark on the task was not chosen either: it needs a schema change (an older agent refuses a newer task database) or a reading of the error text, and it still needs the server's moves to know when the mark ends.
- **When the mark ends:** at the next read after the move is finished or its record is gone. The task then reads "Failed" again, as the agent recorded it; its own text still says it stopped and needed Resume.
- **Known limits:** the mark is shown only with the source chosen, because the move record is the source's. Activity, the MOS notice ("failed", alert priority) and the downloaded report's `state` keep the recorded word; the report adds `needs_resume` to a marked task. If the server's moves cannot be read, no mark is given. An evacuation is marked when an interrupted move to its destination waits, even if the evacuation failed for another reason after that move was left waiting: the workload does need Resume either way.
- **Unchanged:** every step of a move, every check, fence and refusal, the task states the agent records, and the Resume button itself. The mark starts, stops or resumes nothing.
- Not tried on a MOS server.

**2026-12-20 amendment.** A source restart during transfer left a task recorded as `interrupted` on 0.9.26. A destination restart after handover left a `failed` task on 0.9.27. Both needed Resume. Apply the same newest-task rule to either state while the source still lists the move to resume. A retry in progress suppresses the mark. When the mark clears, show the original state. The journal and the ownership checks stay unchanged.

## D-093 Review a minimal report before sharing

The default support export builds a new object solely from known states, validated versions, counts and report-local aliases. It never reads the full activity timeline. A separate private download preserves detailed local troubleshooting after explicit confirmation. The clipboard remains a copy of the view with pairing codes hidden. Visible names and addresses still make it private.

## D-094 Enrollment lasts at most ten minutes

Start closed even on an upgrade from an untimed setup. A direct administrator action opens a fixed window on one server. A full restart closes it. A network worker restart cannot extend it. Check the deadline on discovery, incoming and outgoing requests, privileged signatures and the final registry update. In-flight approvals belong to the original window. A closed node still completes the acknowledgement of an enrolled peer and continues to serve established links. Optional inactivity timeouts can only shorten the window. This supersedes the open-by-default behavior and longer periods in D-039.

The page sends only reviewed identities and addresses. Each direct request still needs its own comparison code and approval. The local console retains its explicit batch command. A downgrade treats an existing window marker as a lock.

## D-095 Link consent

A missing `acceptIntroductions` means direct pairing only, even on upgrade. Pairing with one server does not by itself authorize this server to offer or accept other links. Preserve an administrator's explicit opt-in while enrollment is open. Removing a link and removing a member across a group remain separate operations.

## D-096 Close finished direct enrollment

The last confirmed direct pairing closes the window when no other request from that window is in progress. Track the whole selected batch while the requests are sent. A close notification carries the original window identifier and a directly enrolled fingerprint. The privileged process checks both against current state. An opted-in mesh still needs time for its members to verify introductions, so its original limit applies.

## D-097 Confirm the reviewed automatic move

Each source keeps up to 128 pending reviews in memory for five minutes each. The identifier in the plan task selects a record tied to its authenticated actor, requesting administrator, source, destination, workload, folder and limits. A matching confirmation consumes it before contacting the destination. A retry of the same request still returns the existing task. A new request needs its own plan. Restart, expiry and eviction require another review.

The source re-reads MOS and repeats the signed placement checks using the approved limits. Free capacity may vary within those limits. A change of state, configuration, placement rule, target warning, bind mapping, selected interface identity or pool mount invalidates the review. The destination also checks its local mapping during preparation. The mount table and workload definition stay out of the review record. The local LXC helper compares the bytes it actually parses. This check supplements the existing placement, start and ownership controls. It cannot prove end-to-end network connectivity, reserve capacity between reads or authorize host configuration changes.

New pages and source agents require a review for automatic moves. A destination without mapping revisions can give advice only. Advanced operations retain their own explicit confirmations and authority checks.

## D-098 Detect a stale or missing ownership record

Validate the phase, participants, workload, epoch, artifact state and completion flags together before display or mutation. Trust only private regular files owned by the process with one link. Under the workload lock, sync the JSON record and its directory first, then record the epoch and phase order in that same lock file before returning a grant. Never replace a lock that belongs to an existing record. The next exclusive operation can advance a lagging lock after interruption. A newer lock with an older or missing record refuses starts and cannot authorize a fresh adoption.

The existing empty lock format remains readable. An exclusive ledger operation upgrades it when there is a valid record. This protects against a single stale record in the local store. An old installation cannot enforce this check. It cannot detect a whole-store rollback, the loss of both files, an external copy or a privileged administrator rewriting the files. Recovered machines require isolation and verification before use. No automatic takeover is authorized.

## D-099 Resume the selected transaction only

An interrupted move is a transfer that the source records as fencing, fenced or relinquished without confirmation. Only the second of these guarantees the stop has been confirmed without a grant. In the first case the workload might still run on the source. In the last case it might already run at the destination. The task and page distinguish these conditions.

Resume uses a distinct command carrying the workload, destination and original transaction. The source checks all three against its own ledger at execution, before recording a new intent or fencing anything. Evacuation pins recovery to the transactions it listed. After a completed move or return, the old Resume cannot become a fresh transfer. Older agents can refuse the new command. The page never retries with a generic move.

## D-100 Release scope for managed migration

The 1.0 target now includes offline and compatible live VM movement. Never convert a failed live request into a shutdown. A host resource missing at the destination may be proposed and applied through a separate administrator-approved preparation task. Review the move again afterwards. Managed recovery is required. Automatic failover needs separate design and acceptance after 1.0.

The release plan keeps standalone Docker as a portability target. New adapters must prove exclusive ownership and actual runtime and data outcomes. An item on the roadmap does not confer product support. Track evidence in OL-088 through OL-093 and the compatibility matrix.

## D-101 Preserve stopped LXC intent

Check MOS and native state for the automatic review. Check the native state for all LXC moves at execution and again before fencing. A stopped container requires an updated destination and must have autostart off. The optional stopped flag becomes part of the grant, staging identity, receipt and recovery path. Running moves omit it. Only send the field after the destination advertises the ability to install stopped.

A stopped transfer uses a distinct helper operation and version 2 ownership record. Older helpers or agents must refuse it. The receiver installs the definition with its start check and confirms the stopped state without invoking a start. Only the new owner can accept a later explicit Start. Retained data removal still requires fresh evidence of a running workload. Existing transfers resume with their recorded intent.

## D-102 Grant access separately from pairing

A link grants a health summary by default. A local administrator selects inventory, workload control, host maintenance, Compose deployment and terminal permissions independently for each inbound link. Additional permissions require inventory. Existing host switches still apply. Suspension clears all control grants and keeps approved inventory sharing.

Registry version 3 stores these decisions beside the pinned membership under the same lock. An invitation, introduction, address refresh or network helper cannot set them. Old registries start with summary access. Older agents refuse the new format. A fresh revision binds each review, queued command, maintenance ticket and requesting peer's move plan to the local decision. Re-pairing or granting access again cannot replay an old approval. An already dispatched MOS call may finish. Entire-state rollback remains an external isolation and recovery problem.

## D-103 Check VM requirements without authorizing a move

Use a read-only local system libvirt connection for inventory. The MOS VM list can modify its own index. A missing service, failed query or ambiguous output leaves inventory unknown. The source can request a signed, bounded capability summary from a destination that has granted inventory access. This request has no guest, filesystem or connection parameters.

An administrator may compare a named local guest on demand. Inspect the persistent definition and, for a running guest, its active definition. Check the identity and runtime state again before returning results. Do not persist definitions, paths or native diagnostics. Only the source administrator sees guest details. Discard the comparison when the selection changes.

Capability flags and matching CPU names cannot prove migration safety. This check never grants start authority, issues an execution plan or offers a live-to-offline fallback. Independent start fencing, protected disk and device state, rollback, transport encryption and continuity remain separate release gates.

An optional CPU comparison sends only a validated model name in the signed host request. Each host uses read-only `cpu-compare` with a fixed XML shape, fallback forbidden and a short deadline. Return a bounded result and the number of features explicitly listed by the host. Absent, malformed or repeated feature names leave the count unknown. A match never authorizes a guest configuration change. The hypervisor can expose a different set of instructions.

## D-104 Approve existing LXC bridges independently on each server

Two local administrators can identify the same layer-2 network with one shared label. Accept one Linux bridge per label on a host, one forwarding Ethernet uplink, optionally through a single VLAN device, and no per-port VLAN filtering. Record a local fingerprint covering the bridge, VLAN and uplink identities. The administrator is responsible for checking the switch and network. An interface name, MTU or VLAN number cannot establish reachability.

Labelled moves use dedicated signed requests with workload permission. The source asks for a segment, never a chosen destination interface. The destination verifies its own approval and renders the portable veth setting with its own interface. Both keep the same guest identity and MAC. The profile pins the segment. An older profile can acquire a verified label during otherwise identical preparation. An approval file alone cannot change a pinned segment and a profile alone cannot authorize a new bridge.

Recheck the local wiring and the approved segment on both sides before fencing and on receipt, including preparation and activation. A failed check after relinquishment leaves the ownership protocol in charge of recovery. Reconfirm the same segment locally if the device identity changed. Unlabelled moves keep the earlier same-name protocol. Host network creation and storage changes require independent proposals and authorizations.

## D-105 Read placement state without preparing a host

Use a shared, nonblocking check of existing move records for planning, evacuation and maintenance readiness. A missing first-use directory can have no ownership record. A missing record with a saved position or an active writer prevents a decision. Keep task history and audit records separate from workload authority.

During advanced previews and signed placement checks the native helper receives a pinned pool descriptor. It can check existing definitions, storage and locks. It may neither create staging and authority folders nor repair permissions. Only the three inspection operations accept this descriptor. An actual transfer acquires the ordinary execution locks and rechecks its inputs.

## D-106 Use the verified native LXC pool independently of plugin storage

Only a local MOS administrator can approve the mounted ext4 pool already backing the native LXC directory. A single-use review binds the administrator, local node, proposed location, previous choice, current mount records and existing profiles for five minutes. The server rechecks these facts on confirmation. Peers supply neither a path nor a pool selection.

Use mount IDs, the filesystem root and the open directory to compare direct and bind-mounted paths. Check the block device against its unique filesystem UUID alias. Persist the pool name and a local digest of the node, filesystem UUID, relative folder and inode. Raw block identifiers and native paths stay local. Reject changed placement, ambiguous aliases and missing approval for pinned profiles. A remount invalidates an outstanding move review. Existing profiles on plugin storage retain their original policy.

Keep workload data, transfer archives and retention together. Keep the identity, ownership records, start checks and templates on the original state storage. The runtime verifies both directory trees. An ordinary move can neither relocate existing profiles nor configure a host pool.

**Approval update, 2026-12-22.** For this choice, D-107, D-113 and D-122, require the same live MOS login at review and confirmation. Bind the reviewed evidence to the login in memory and discard the review on a failed final login check. A new session for the same account needs a new review. Keep signed disconnects between servers separate from the local administrator’s authorization.

## D-107 Review a direct return after one intervening transfer

After A → B → C, A can approve C as a move peer for this workload. A must hold a completed outbound transfer to B. B must have completed the next transfer to C and know A and C as peers of this workload. C must hold the corresponding ownership record. Both answer signed requests. Compare a digest of the exact handoff, including the workload ID, transaction and epoch. C requires that digest before it answers. Check the saved profiles, link permissions and local controls again during preparation. Every server still makes its own placement and start decisions.

Only a local MOS administrator on A can confirm the named owner and workload. A fresh review and the resulting permission each last five minutes. No unused permission survives agent restart. Cancellation consumes the exact pending permission, and a different permission invalidates a reviewed move. On successful preparation the normal saved profile records the additional peer for future moves and recovery. The permission never grants an ownership epoch. Keep the existing route via B available if direct return cannot be verified.

## D-108 Serialize VM launch reservations with offline handover

A VM launch can still be in progress when a separate query reports the guest stopped. Persist a reservation under the same per-workload lock as the first fencing transition. Each attempt belongs to one local registration, node, workload, epoch and revision. A start callback refuses a busy lock. A transfer refuses any outstanding launch. The reservation outlives the helper and has no timeout. Clearing it requires the exact attempt and trusted local evidence that execution has ended and no pending launch can complete.

Use a separate VM record version, with the local registration digest and an independent revision and record digest in the lock. Missing or inconsistent copies require investigation. Legacy records retain their format. Native bindings stay local. VM grants require explicit stopped intent, and the existing container endpoints reject them. The ledger is only one prerequisite. No hook, guest operation or VM transport is installed or enabled here.

## D-109 Bind a stopped VM to an independently approved disk

**2026-12-21.** The read-only inventory can omit fields. For registration use a separate closed profile of the [libvirt domain format](https://www.libvirt.org/formatdomain.html). Recognize one inactive x86 KVM guest with BIOS, a versioned i440fx machine, a single raw virtio disk and at most one bridged virtio interface. Reject unknown elements, duplicate settings, firmware state, external files, passthrough devices, backing references and unsupported CPU policies. Flag host CPU dependence separately.

An administrator must identify the local disk and runtime independently. Verify an exact writable ext4 mount, root ownership, directory access and one regular file with a single link. Bind the whole accepted definition, runtime UID, mount and object identities to the local D-108 ledger. Keep these inputs private. A matching registration alone cannot authorize execution. Recheck under native exclusion before any start or transfer and verify content separately during copy.

## D-110 Stage a stopped VM disk without granting execution

**2026-12-21.** Under a durable D-108 fence, reopen the approved D-109 file, check identity and content, and recheck after reading. Commit the digest and exact length to the transfer intent and the guest layout. Exclude the two local placement names from the portable digest. Keep the UUID, CPU, hardware, MAC and every other accepted setting. Require a named CPU for the first supported profile.

The receiver checks its own separately approved destination, the authenticated sender, the expected intent and the offer. It writes only to a new private file or a verified partial copy of that transaction. Identify the file using its mount, inode and birth time. Reuse the artifact protocol for conditional requests, range validation, content verification and sync. A copied marker cannot authorize another file. Existing and retained disks remain untouched. Staging is independent of activation and has no VM network endpoint.

## D-111 Verify the installed disk at a stopped handover

**2026-12-21.** Require native exclusion around the source read, the destination installation and both changes of ownership. The source checks the verified destination and rehashes the file inside the final ledger transition. The receiver verifies the saved receipt, name, access list, registration and contents inside its own locked acceptance. An interruption after relinquishment can send the same grant again. No step starts a guest.

Before exposing a name, sync a private receipt for the original staged object, offer and placement. Use [renameat2 with RENAME_NOREPLACE](https://man7.org/linux/man-pages/man2/rename.2.html). [Sync the directory](https://www.man7.org/linux/man-pages/man2/fsync.2.html) as well as the file. Only then remove the staging marker and install the approved user access list. A retry checks the same inode and evidence at each boundary. Missing or ambiguous evidence requires investigation.

A direct return requires the earlier acknowledged handover, a fresh approval for a different filename and the next ownership epoch. Record the digest of that earlier binding and grant while prepared, so a replay cannot substitute another history. Keep the old file intact. Native launch interception, authenticated transfer endpoints, explicit placement review and real guest validation remain open.

## D-112 Verify a dedicated VM folder below a MOS-owned pool

**2026-12-21.** A writable parent can normally replace a root-owned child. Keep the ordinary D-109 rule for unreviewed locations. Offer a separate explicit check of an existing immutable directory directly below a verified ext4 mount. Verify both the MOS service identity and the independently identified KVM runtime account. Require root ownership and a traversal-only grant to that account on the protected directory. The exact layout beneath it is `guests/<name>/<disk>.raw`. The two inner directories and file must satisfy D-109.

Check [statx](https://man7.org/linux/man-pages/man2/statx.2.html) and the [inode flags](https://man7.org/linux/man-pages/man2/FS_IOC_GETFLAGS.2const.html) on the same open directory. The [Linux VFS](https://github.com/torvalds/linux/blob/v6.18/fs/namei.c#L3055-L3097) checks the immutable bit before unlink or rename. Verify the immediate child and recheck after traversal. Bind the exact mount, parent and child identities to every registration and staged file. Never treat another directory at the same path as the approved one.

The local read-only page reports the status of the selected plugin pool and, on request, a named folder. It cannot create that folder, change attributes, register a guest or convey approval. The threat model trusts the kernel and privileged local administrators. Pool availability, reboot revalidation, writer exclusion and synchronous start checks remain separate requirements.

## D-113 Keep host preparation separate from moving a workload

**2026-12-22.** A signed response can report a missing network mapping. The move plan describes the source's approved label, VLAN, MTU or combined storage requirement. Only the local administrator on the destination can choose hardware. Keep device identities out of move tasks, peer APIs, activity and copied views. Never create a host resource during a plan, move or retry.

**Current scope.** Offer read-only hardware checks and a proposed change to this server. The running agent has no host change driver. Kernel inventory cannot establish MOS assignments, independent recovery, switch configuration or disk disposability. A real provider must guarantee those facts and compare the target again under its native change lock. A provider that cannot do that must refuse. No command or setting turns the test provider on.

**Approval.** Bind each decision to one server, boot, administrator, MOS session, operation, physical identity, local settings, expected result and previous operation. Require a fresh five-minute single-use review. Never turn a mount into initialization. For a new pool, spend a first review to obtain a separate initialization review. Require the administrator to type the exact disk worldwide name and check the destructive action. Disallow system, shared, assigned, ambiguous, partitioned or unverified media.

**Recovery.** The existing SQLite task store keeps a separate local table for up to 100 decisions. It holds an operation ID, administrator, times, operation, node, minimum space, state and digests. Ordinary task workers cannot replay it. Reserve one slot and check again before submission. Pending work blocks conflicting queued operations and new starts. Safety stops and read-only checks remain possible. A lost reply requires a local inspection. Network confirmation is specific to the pending operation and requires rollback armed before restart and independent management, peer, storage and segment checks. Verify registration, filesystem, mount, writability and free space after any pool change. Never treat formatting as reversible. Recovery does not send or confirm a change.

The local simulation covers these transitions. Real hardware qualification, rollback across service loss, conflicting native operations and reboot persistence remain open under OL-091.

## D-114 Check registered VM starts twice before execution

**2026-12-22.** Use two synchronous libvirt QEMU callbacks for a future dedicated, fully managed hypervisor. Reject new execution by default. Restrict scope to independently approved disconnected guests. Require an exact local registration, including the disk and its access list. Reject unknown names, renamed guests, alternate storage, incoming migration, restore and attach. A shared hypervisor with unrelated workloads needs separate qualification before deploying any hook.

Record a launch reservation at `prepare begin`. At `start begin` require the same boot, root hypervisor executable, process ID, process start time, active domain ID and local registration. Atomically consume this admission. Both steps recheck the registration under the nonblocking ownership lock. Never contact libvirt from its own callback or rewrite the XML. Only recognize specific generated attributes and elements before startup. Leave active terminal paths, hotplug and networking out of the accepted profile.

`started` can arrive after execution has begun. Failing a reconnect can terminate an existing guest. Neither is an admission point. Shutdown notifications can be late or incomplete. Never clear a reservation from a notification. Require separate proof of a fully stopped attempt under exclusion before handover. The local interface installs nothing. A durable deployment, a complete local catalog, independent stop verification and real callback evidence remain open under OL-092.

## D-115 Separate boot authorization from durable VM ownership

**2026-12-22.** Build a standalone QEMU launch verifier as an opt-in qualification target only. Keep it out of plugin binaries, installers and service changes. There is no operator command or peer endpoint to enroll a guest. The verifier must never run on a mixed hypervisor without a policy for unrelated workloads.

Use a private catalog for this boot under a fixed root-owned directory. Require one approved pool, one dedicated directory, an independently protected authority directory and unique guest registrations. Verify the actual mount and directory identity with open descriptors. When the MOS account owns the pool, require the independently approved immutable directory from D-112. Keep the authority directory separate from the guest disks.

Catalog creation requires an existing matching record for every entry, no pending launch, native exclusion and an existing private boot directory. Refuse a conflicting rewrite. Canonical encoding and a checksum catch corruption. The boot file alone cannot grant ownership. Check the persistent authority on every launch. Reboot with a missing or stale catalog must deny new execution until independent, trusted revalidation. Deployment, revalidation, enrollment, stopped evidence and change or removal procedures remain open.

## D-116 Record process exit before releasing a native VM reservation

**2026-12-22.** An admitted launch can still be starting while another query reports the guest stopped. Match the exact hypervisor invocation, domain and disk to a running QEMU process. Hold a kernel reference to that process. Record its exit under the same ownership lock and advance the local revision. A cancelled observation, lost process handle, absent PID file, late release message or changed daemon cannot supply that evidence.

Exit is one fact. Retain the reservation until independent stopped evidence matches the reviewed revision. Require the same local catalog, persistent guest identity, expected definition, restored file owner and access list, no autostart, saved state, snapshots or checkpoints, and no remaining guest PID. Repeat verification inside the lock before clearing. An attempt interrupted before its final admission can be cancelled only under this exclusion with stopped proof. A later start callback must fail.

Use a separate read-only query outside the libvirt callback. Keep guest definitions and process identity private. No launch observer, recovery endpoint or host service is enabled in the installed plugin. If the observer misses the entire admitted run or cannot establish the stopped state, keep the reservation for managed investigation.

## D-117 Check competing VM jobs separately from host capabilities

**2026-12-22.** Only a local administrator can request the guest comparison. A linked server still receives the host question and optional CPU model only. For a running guest, check the local domain job before and after inspecting disk health and block jobs. Report uncertainty if the active and saved layout differ, a target is ambiguous or a result cannot be read. A job observed in progress stays a blocker even if it finishes during the check. No job is started, paused, cancelled or resumed.

Check exact local migration options separately for live state and full disk copy. A supported option says nothing about access to the other host, negotiated encryption, version compatibility or who can resume a paused guest. A live transfer requires all of those checks again at handover. Keep execution disabled.

## D-118 Separate live replication, handover and execution

**2026-12-22.** Use distinct local receipt types for a live move. A stopped archive and an ordinary start grant cannot represent this operation. A running source must match the admitted process. The receiving system reserves an independently approved empty file under native exclusion. The source records one dispatch before asking the native engine to begin. A receiver consumes the reservation before launch and must remain paused and isolated from independent writers.

A verified paused checkpoint commits the destination to wait. The source can relinquish only after independently observing its original process exit, verifying the writer fence and matching the same checkpoint. Acceptance on the destination still leaves the guest paused. Persist a single resume intent, then verify execution independently. A lost reply calls for inspection. Never repeat an uncertain dispatch or resume. Cancellation before the paused commitment requires an authenticated terminal cancellation on the destination and the original running process on the source. An admitted receiver needs its own exit evidence.

The version-four authority record and its lock retain the reviewed layout, byte count, placement commitment, per-attempt identities and decisions. The previous format remains unchanged for ordinary registrations. Require a new disk and match the retained registration and confirmed decision on direct return. Never overwrite a retained file.

The first protocol covers a full local replica. Native exclusion, disk consistency, isolated authenticated transport, XML remapping and client continuity require independent proof. The test harness supplies simulated native observations. No command, hook or peer endpoint starts a live migration. Shared storage still requires an independently verified writer fence.

## D-119 Pairing approval belongs to one waiting request

**2026-12-22.** An administrator may withdraw a request while the other server is already replying. Serialize local enrollment with cancellation and replacement. After validating the approval, require the exact request still waiting and check its lifetime. Carry the original local window deadline over the private helper channel and compare it under the registry lock when either end adds a direct peer. Keep the wire exchange unchanged.

An approval already recorded at the other end remains that administrator's decision. Show how to remove a one-sided link. When either side reports expiry, explain the same recovery. Never infer that the other administrator made no change.

## D-120 Compare standalone Docker sources without exporting their settings

**2026-12-22.** A MOS template can survive an unsuccessful deployment. Use the runtime, saved template and boot list as separate observations. Check the image identity, restart and update policies, port bindings, network mode, declared paths, host dependencies and changes outside mounted storage. Look for dependencies in stopped containers as well as running ones. Treat a changed target, template or boot record as a stale comparison.

Only a local administrator can start this bounded check. Send back fixed findings and counts. Keep the settings and any dependency names out of reports and activity. A matching local path does not prove common storage. A clean writable layer does not prove application consistency. No observation supplies a start permit. Standalone transfer remains blocked until direct Docker starts, MOS recreation, boot, restart policies and watchdog actions can all be excluded on the previous owner.

## D-121 Require direct approval when returning after removal

**2026-12-22.** A first introduction may link two new partners when each has explicitly allowed introductions. A retry for an existing partner may acknowledge the current link. Once either identity is recorded locally but missing from the current links, refuse an introduction for that node ID or key. This conservative rule also covers a withdrawn provisional introduction. A fresh direct pairing gets summary access only. The same rule applies when an introduction comes from a different server.

Use the private first-key record already maintained by the registry writer. Check that record, the original local window and the introducer's current membership under the same lock as the change. Keep the record out of the network mirror. Require a private, bounded, unambiguous file and refuse to recreate a missing history for an existing version 3 registry. Reject a new node ID for a recorded key even during direct enrollment. Preserve the ability to reduce permissions and remove links. Older backups require separate reconciliation.

## D-122 Review one link and confirm each end independently

**2026-12-22.** Removing a link revokes access and can interrupt a transfer. Before confirmation, show permissions, the affected local move profiles, queued and running tasks and the recipients of optional notices. Warn when a check is incomplete. Preserve the ability to revoke access during a storage outage. Never change ownership or remove workload data during this action.

Bind one local confirmation to the administrator, current link, observed impact, notice choice and reviewed recipients. Consume it once, within five minutes. Check the exact grant again under the registry lock. The signed reciprocal request uses a separate one-use confirmation issued by the other server for its current link. This prevents an old signed disconnect from removing a new enrollment. An offline or older server may need local removal there. Confirmed local removal stands independently. Other servers receive suggestions only.

## D-123 Confirm pairing decisions and limit the data sent to MOS

**2026-12-22.** A failed decline followed by a worker restart could bring back a request from the previous file. A pairing reminder may also be forwarded by MOS. Use a fixed reminder with no caller-controlled text, peer name or comparison code. Keep the comparison on the two administrator pages.

The main process checks the pending records and confirms both the private file and the worker copy. A missing confirmation stops enrollment. A failed local request attempts to cancel the remote request. A completed grant may outlast a failed approval reply, so report a possible one-sided link and require a new window for another attempt. Refuse to serve an approval once its link is removed or the request expires. Remove expired comparison inputs on cleanup. Retain a one-sided warning for recovery.

Only project the peer identities needed for network operations to the worker. Keep the authoritative permissions, permission revisions, first-key history and used invitation record with the main process. The worker still handles sensitive pending requests. A state backup must be protected independently.

## D-124 Bind a stopped VM copy to both local approvals and one encrypted connection

**2026-12-22.** The source must already be fenced. Both main processes require the same reviewed offer, a current local approval and workload access for the enrolled peer. Each uses the existing node identity for TLS 1.3 and signs a separate role message bound to the connection and exact offer. The network helper's two signing interfaces reject those messages. The relay receives no disk path, guest credentials or decryption key.

The destination chooses a resume offset from its protected staging file. Reuse the archive path's length, checksum and sync checks. Verify the entire disk, including a retained prefix. Require successful source checks after the last byte, destination preparation, durable source release, destination acceptance and source confirmation in that order. Recheck permissions after native lock waits and before release and acceptance. A committed source can repeat delivery of the original grant only. Refuse to reconstruct a lost preparation from a grant alone.

This is an internal engine. The tests use independent local files, generated test identities and an in-memory connection. They simulate native exclusion and approval lookup. Actual enrollment, a relay through the network workers, a real native lock and the MOS integration must pass separately. Add no listener or start operation here.

## D-125 Require owner-only database and log files

**2026-12-22.** A private directory can still contain a more broadly readable file. Create the main database with mode 0600 before SQLite opens it, and check all existing recovery files before use. Require a private task directory, reopen the database without automatic creation and verify the main file identity and side file modes after initialization. Refuse a new store beside orphaned recovery files. Leave unrelated files and directories unchanged.

Pin the directory and check file metadata without opening an extra data descriptor. Accept previous owner-controlled readable files only after restricting them to 0600. This avoids a process-wide change to the file creation mask. Apply the same protection to the active and previous log generations. Keep external rotation support. Never follow links or assume that restrictive permissions establish encryption.

## D-126 Bind both stopped VM decisions to the same reviewed order

**2026-12-22.** A third server can request a move. Both endpoints must independently verify that request, their own placement, the direct workload link and any additional link from the initiating server. Use a common request ID and bind the original source registration and destination directory to the connection proof. A direct return also binds the old disk registration and its confirmed grant. Changing either placement requires a new order.

A local review expires after five minutes and has one confirmation attempt. Confirm only against the previous decision seen at review time. Persist two hashes in the existing private VM authority directory. Bind the decision to its specific file, directory, boot, local identity, authenticated principal, order and link revisions. Store the revision with the trusted task when integrating the task runner. A revision alone grants nothing. A cancellation creates a new generation even when the next request is identical. Never infer permission to start from an approval or from its withdrawal.

An in-progress check must be able to run while the owning operation holds the native, directory and ledger locks. Reobserve the directory identity without reacquiring the same lock. Keep the exclusive checks for every mutation. Verify the actual session, task, placement and native control integrations before enabling this route.

## D-127 Recover stopped VM transfers through the existing task workers

**2026-12-22.** Give each endpoint a local task and preserve the initiating request ID on both. Store the decision revision and the exact order in the private task input. Require the local MOS administrator to authenticate again after a service restart. Bind the account ID and name to the individual request. Never save a session credential in the task. The administrator enabling controls on each endpoint can be different.

An uncertain submission first checks for an existing matching request. A duplicate returns the original task. Reject changed input and bypasses through the ordinary command queue. A running worker needs the original store, active worker lifetime, matching database row and input, active controls, current host checks, original approved account and current grants. Verify before connecting and again under the transfer locks. Withdrawal, a mismatch or a failed connection can leave the workload stopped. There is no automatic promotion or fallback.

Local tests use two real task stores and workers. MOS replies, native control and network connections are supplied by fixtures. Keep the runtime absent in the installed agent until the order, relay, native exclusion and start controls are proven together.

## D-128 Coordinate stopped VM requests through signed control messages

**2026-12-22.** The initiating dashboard can be on either participant or a third server. Resolve each order independently at both endpoints. Send only the common request ID, a digest of the order, temporary review tickets and task receipts through signed control. A peer cannot forward the request or supply the other server’s local placement.

Check both reviews under current authority before either confirmation. Submit the receiver first. Require its authenticated reply before asking the sender to proceed. Each endpoint consumes its own checked ticket once. A lost reply can leave one or both tasks queued. Show an uncertain result and look up receipts using the original request without issuing another transfer. An empty result does not authorize a retry, a start or a change of owner.

Local tests exercise the control protocol over mutually authenticated connections. Production still needs a protected local resolver, a bounded transfer path, independent native exclusion and evidence from MOS. Leave the installed runtime disabled.

## D-129 Carry the stopped VM disk through two bounded downloads

**2026-12-22.** Reuse the existing signed peer routes, TLS transport, network proxies and local descriptor channels. Give each active worker a single temporary stream for its reviewed peer. Both workers ask for the other end’s ticket. Each waits for the reciprocal lookup before opening its signed GET. An early failed download must not strand a peer that is still looking for the local port. Separate directions keep acknowledgements moving while a large disk is in flight. No new listener, dial address, disk name, remote offset or general forwarding command is needed.

Bind each one-use stream to the local task, enrolled partner, permission revision and agreed order. A fresh attempt gets new identifiers. Allow at most one reserved stream on a server and four waiting peers, one wait per peer. Limit the join and initial authentication to 30 seconds each. A write to a stopped reader also has a 30-second limit. Both participants bound the forward stream by the approved disk length plus five percent and 1 MiB, and the return stream by 1 MiB. Keep the task’s overall deadline.

Only the privileged endpoints authenticate and interpret the inner TLS records. The network process can interrupt a transfer or observe its timing, length and routing metadata. No success status from the relay transfers ownership. Prove recovery, placement, throughput, exclusive launch checks and native registration on real hosts before enabling this transport.

## D-130 Pin the identity directory and verify the same files through use

**2026-12-22.** Follow no symlinks in the configured identity path. Require a private owned directory and bounded, singly linked regular files on its mount. Check ownership and mode on inert file descriptors before reading. Read the same objects, verify the public record and private key together and compare both directory entries again. Keep malformed values out of diagnostics. An identity lookup or signing request never changes permissions. During startup, restrict a matching key only through its open descriptor, after checking the remembered node ID where present.

Serialize first initialization. Publish a private staging record before the key, then commit the public record last without overwriting another record. A matching interrupted pair can finish with its original ID. Preserve a usable key whose record is missing. Only a short, isolated incomplete write from older initialization is eligible for the previous recovery behavior. Existing public records with mode 0644 and private boot-media modes remain readable. If the filesystem cannot enforce private access, refuse initialization.

These checks cannot detect replacement of an entire valid store before startup, undo prior disclosure or guarantee confidentiality of backups. Protect the storage and keep the original identity with its own server.

## D-131 Keep redacted support available through status failures

**2026-12-22.** The health card owns the redacted preview so it remains reachable while server identity and settings are unavailable. An open preview follows completed refreshes, including partial failures. Save writes the displayed JSON and waits for any refresh to complete. Closing the preview or switching sections clears it. Missing identity cannot make two absent IDs match. Missing readings use null so an outage cannot imply zero tasks or an empty cluster.

Keep activity, names, identifiers and free-form errors out of the fixed report format. The separate private download still requires explicit confirmation.

## D-132 Pin container archives and the original unlock during use

**2026-12-22.** Only accept a private, single-link file through a pinned transfer directory. Open a pre-existing file through its inspected descriptor. Only the receiver can create a missing prefix, with exclusive creation and a nonblocking lock. Do not repair, overwrite or discard an unsafe entry. The verified descriptor goes to native preparation.

Keep the current unlock revision in memory for running control tasks and incoming transfer requests. A lock or change of account cancels that authority even when the same session returns. The original transaction and its signed manifest still govern an explicit resume. Check for link, storage and source ownership changes while reading. Rate-limit repeated checks against MOS. A partial stream cannot serve as a receipt.

## D-133 Resolve stopped VM orders from a private local record

**2026-12-22.** Keep one immutable order per request on the approved local pool. An endpoint accepts a new order only against a matching local placement and an already fenced source or vacant destination. Preserve the old disk separately on return. No peer can select a filename or supply a local definition through the lookup.

Reconstruct the catalog from independent local enrollment on worker restart. Check the record and live disk or directory again inside the transfer locks without reacquiring the ownership ledger. A retry must match the original request, endpoints, offer, placements, boot and authority directory. The record neither signs a request nor replaces confirmation. Never restore authority from a copied order or a surviving task. Keep VM execution disabled pending native integration and managed recovery.

## D-134 Compare the selected LXC backup listing before an automatic move

**2026-12-22.** MOS returns a flat list from `GET /lxc/containers/:name/backups` and can return an empty list for absent settings or a storage read error. Never infer the safety, age relative to preparation or completeness of backups from this response. Keep the warning visible for zero, absent and unreadable results.

Read only the selected container on the source. Preserve a count for the plan and a private, order-independent comparison in the review. Reject a changed observation before preparation and again before entering source exclusion. Unchanged unknown results remain advisory. Keep the existing checks for active operations. Do not consult the listing to complete an interrupted handover. This is no protection against a later independent restore.

## D-135 Authenticate durable live VM replies separately from dispatch

**2026-12-22.** Use one pinned TLS connection for one expected offer, slot, pause, grant, running acknowledgement or cancellation. Share the authentication checks with the stopped disk channel while separating the negotiated protocol, exporter and role signatures. Bind the request, initiating member, entire approved live plan and expected message into the proof. Both workers independently require a current local decision and the saved access grants.

Send only the required receipt fields in a canonical message of at most 256 bytes. Check the source of the reply against the durable record again after permission checks. Check the receiving ledger before and after acknowledgement. Recover a missed reply only at a compatible stage, including a confirmed direct return with a different disk binding. A receipt cannot recreate the single-use copy dispatch. All native transitions still need fresh local evidence under exclusion. This change supplies no route, VM execution or automatic retry.

## D-136 Require both data connections for one live dispatch

**2026-12-22.** The [libvirt migration guide](https://libvirt.org/migration.html) describes Unix sockets for VM state and NBD disk traffic. Keep the management interface outside this transport. Initially qualify one state stream and one full disk replica. Use distinct pinned TLS purposes for the two streams, each bound to the whole slot, request, initiator and reviewed limits. Never dial a peer-provided target.

All local copies of a dispatch share one use. Spend it before authentication. Require both authenticated paths before the destination admits the exact paused invocation under exclusion. A missed admission reply cannot authorize another attempt. The workers can open their local data sockets independently so disk traffic need not wait for the state stream. Bound both directions, recheck access during the copy and require explicit end records and acknowledgements. A transport error leaves the records intact for investigation.

The protected host integration must still validate the Unix endpoints, enforce writer and resume exclusion and independently verify a complete native checkpoint. A successful relay cannot prove guest continuity or a valid disk image. This decision introduces no listener, hook, remote management interface or running migration action.

## D-137 Bind local VM data sockets to the observed guest process

**2026-12-22.** Use the private boot catalog and the same kernel process observation as the exit check. Match the invocation, worker role, approved workload, portable definition and exact disk. Recheck the full observation around socket acquisition outside libvirt callbacks. Keep the process handle open while both channels are in use. A refused local setup consumes the pending source dispatch.

Only accept a connected local stream for the expected role and purpose in the reviewed request directory. Require matching kernel UID, GID, PID and a fresh process descriptor obtained directly from the socket. An incoming observation must show a persistent definition, active XML and a stable migration pause. Reject other creators and unverified states. No socket is created by this verifier. The invoker must protect creation and retention, exclude other writers and resume paths, and independently prove the final checkpoint and process exit.

## D-138 Restrict temporary VM socket access to one job

**2026-12-22.** Check both the local approval and the current ledger before creating any native endpoint. Bind each pair to a new request directory under a pinned, service-owned root. Never adopt an existing directory. Hold the native reservation throughout. The source may accept once on each verified socket. The destination removes runtime access before dialing. Every use still needs the D-137 peer check.

Cancel access on the pinned directory even during a delayed approval or native setup. Disable automatic unlink on listener close. Require independent release evidence and recheck both identities before removing only the enrolled entries. A failed or uncertain setup leaves a private directory for review. Native integration must provide exclusive use, including against other processes with the same UID, enforce the process lifetime and reconcile interrupted jobs after a restart. No VM action is enabled.

## D-139 Show live archive progress without journaling byte counts

**2026-12-22.** A source worker associates one active LXC or Compose archive with the current task and exact ownership grant. A resumed move gets its own task. Evacuation replaces the observation for each workload. Measure only successful writes of a matching full or resumed HTTP response, keep the receiver's requested prefix separate and clear estimates on a pause. A source write can be buffered. Only the existing destination protocol can confirm preparation and handover.

Read these numbers from memory on the usual task refresh. Show them under Workloads, Moves and Tasks on the selected server or through a signed workload-authorized link. Do not include paths, digests, new identifiers or archive data. Store no samples on disk. Drop the observation on every exit. Stale writers cannot advance a later task. Older agents continue to report the existing stage percentage.

## D-140 Recheck the reviewed state before confirmation and follow the accepted task

**2026-12-22.** A Compose workload can remain in the inventory when it stops. An earlier dashboard still offered the running plan and described the task as running even after the agent correctly refused preparation. Compare the exact workload in the selected source inventory with the reviewed running or stopped state on refresh and on a fresh read before prompting. Withdraw ambiguous or changed reviews and preserve blocked diagnostic reports. The source remains responsible for checking the current review and resources, including changes after a dashboard read.

Track the submitted task by source and ID separately from the form. Derive its outcome from the current task records, using a neutral receipt if visibility is lost. Keep failure and recovery visible even when the journal closes the entry at 100 percent. No change to review authority, reuse, transfer or recovery permissions.

## D-141 Derive a stopped VM order from two independent local observations

**2026-12-22.** Accept no preassembled order from the network. Each endpoint needs a locally enrolled guest, a stopped intent, the same request and initiator, a local authorization check, and a current workload grant for each other participant. Compare the portable layout, disk size and intent through a dedicated authenticated connection. The source must already be fenced. Calculate its disk checksum while holding native writer exclusion and the ledger. Release local locks before waiting on a peer. Recheck the image and both placements before recording the order.

Exchange only fixed-size digests inside this connection. Neither endpoint can select a remote path. The two durable acknowledgements precede ordinary transfer review. A lost acknowledgement can leave one or both records present. Repeat only the identical measurement and order on a new connection. A record alone authorizes no copy, start or release. Keep the mechanism internal until native exclusion and recovery are qualified.

## D-142 Keep VM measurement, pending review and approved recovery separate

**2026-12-22.** Each main process looks up the exact approved intent by request and verified local administrator. Only a local worker can initiate agreement. Use a distinct planning reference and a 64 KiB limit per direction on the signed relay. No transfer task is created by a match. The subsequent review checks the local intent again before accepting a task. Continue to check the intent during execution and recovery. A missing provider or withdrawn approval blocks the operation.

The same administrator can sign back in to recover a previously approved task. A pending confirmation or running attempt ends when controls lock. Keep the original unlock revision in memory at each participant and the initiating dashboard. A new review after a lock replaces the old ticket. Keep unlock revisions out of the durable task and peer messages.

## D-143 Record both local approvals independently and keep withdrawals final

**2026-12-22.** Each enrolled server checks its own current administrator, host interlock, disk or slot, authority and links before recording a proposal. The private record binds the exact request and intent to the original account proof, host identity, link grants, local registration, retained disk, boot, protected directory and file. A checksum detects accidental corruption or copying. Protection depends on the host and the independent catalog. The record contains no session, name, XML or path. Never accept a peer request as local approval.

Withdrawal can proceed during a signed exchange and without a working peer or disk. It replaces the local record with a terminal marker, retaining only the request ID and the withdrawal state. A delayed worker cannot overwrite that marker. Reopening requires the same current administrator and original binding. An approval never adopts, fences, releases a reservation, copies a disk or authorizes a start. Keep this interface internal until host protections are qualified.

## D-144 Confirm both hosts before denying new VM starts

**2026-12-22.** Fencing is a separate administrator action. A proposal, a read-only comparison and a move approval each have different effects. Require a local decision for the exact stopped intent at each end, current administrator and link checks, host compatibility and native writer exclusion. Authenticate the two decisions over a dedicated bounded channel tied to the request, initiator, transaction, source, destination, workload, epoch, layout and size. The destination checks its own empty slot, previous transfer and free space before responding. A readiness reply never reserves capacity. Recheck during staging.

Only a source that already owns the stopped VM may deny new starts. Serialize that decision with withdrawal and launch. A pending launch, mismatched fence or unfinished external quarantine blocks the operation. This path performs no shutdown, native mutation, job submission or disk copy. The ledger changes once while native exclusion holds. No network call holds either lock. A late failure can leave the source fenced. Recheck both hosts for the same intent on a fresh connection. Never grant ownership or reverse a fence based on a timeout. A withdrawal after fencing requires managed recovery. Keep the internal entry point unreachable from clients until independent host protection and recovery pass.

## D-145 Limit pairing codes to current comparisons

**2026-12-22.** Show a comparison while the local request is waiting inside its original enrollment window. Keep incomplete-link warnings after approval without the old code. The agent reports a relative deadline to avoid relying on matching browser and server clocks. The page accounts for query time, clears failed or hidden readings and rejects superseded answers. Recheck the exact request before approval. The agent still independently enforces the request and original window.

Use a dedicated server list for the read-only HTTP page. It assembles discovery rows without consulting the pairing request store. Never fall back to full pairing data when the list is unavailable. This does not secure an HTTP session. Use HTTPS for MOS.

## D-146 Guide pairing through separate comparisons and local link checks

**2026-12-22.** Put pending comparisons above discovery and keep each code beside its own server. Show what new links share before asking for approval. Leaving the comparison invalidates an approval waiting for a fresh reading, even if the user returns immediately.

Track at most the current visit's 32 outgoing and eight incoming identities. Keep names, addresses, full fingerprints and the registry reading number in memory. Exclude comparison codes from this history. When a request disappears, require a later successful local registry reading and compare the full peer fingerprint. Distinguish a missing local link, an unavailable registry and a local link with unconfirmed reachability. Rechecking the results sends no pairing action. One-sided decisions retain their specific recovery instructions.

## D-147 Recover a withdrawn stopped move under a fresh request

**2026-12-22.** A withdrawal is final for that request. Before measurement the two administrators may propose the exact fenced intent again under a new ID. They repeat readiness and measurement. A fence is never reversed by a timeout, disappearance of a job or withdrawal of consent.

After measurement, require the original order and a terminal withdrawal on each participant. Each local administrator reviews the old reference and the same fresh ID. Compare every field of the local order, including the initiating server, transaction, epoch, disk manifest and both placements. Recheck the current account, links, storage, native interlock and local ownership. An existing installation must have its own original receipt. A pending start blocks recovery. A destination without an installed disk can resume private staging only before preparation.

Persist the new order before its approval. The approval depends on the old order and withdrawal marker on every use. Replacing the ID creates no task and changes no ownership. The initiator must obtain a fresh two-server review and confirmation. Either missing decision blocks the operation. Retain failed tasks under the original ID. After handover only the original grant may be sent again. Keep the entry point internal until host exclusion, reconciliation and restart behavior pass on supported installations.

## D-148 Account for empty Docker mount destinations

**2026-12-22.** An added path in Docker’s list of changes may be an empty mount directory or it may conceal files. Report a local observation only when the MOS definition and the exited, managed container agree on the binds, the root filesystem is read-only and the restart policy is disabled. Accept only simple top-level names and a complete match to at most eight additions.

Use the standard local overlay2 store. Require the matching init layer, distinct image layers and the expected root ownership. Inspect directories through pinned descriptors without following links, crossing mounts below the store or opening application files. Check for the single standard OverlayFS filesystem identity marker on the upper root by name and length. Block unfamiliar attributes, missing visibility, unexpected entries or modes, and any lower-layer object at a bind destination.

Repeat the change list, directory checks and source inspection before returning the observation. Discard changed results. Keep backing paths, directory names and identifiers out of the report. This provides no permission to move, recreate or start a container.

Keep process exit and application results independent from this storage observation. A nonzero exit stays visible even if the bind destinations are empty. Conflicting process state prevents the directory check. Never infer that a successful exit verified any files.

## D-149 Check the saved pool against the actual mounted filesystem

**2026-12-22.** A host preview can answer whether a registered single-device ext4 pool is already usable for the requested capacity. Match the saved pool and filesystem to one disk with a stable identity. Accept a whole-disk filesystem or the first and only GPT partition. Never offer a partition as a disk for initialization. Block ambiguous registrations, dependent devices, changed observations and unverified mounts.

Use the kernel device, held mount root, filesystem identity and available space. Report a shortage independently of raw disk size. Leave the existing mount alone when the requirement is met. Neither result issues an approval, reserves space or changes a move plan.

For the simulated change path, bind the mount receipt to the expected media, filesystem and registration. Recheck the original administrator session before any effect. Require an independent mount observation before accepting success or recovering a missing reply. Contradictory network and storage effects always require inspection. Never confirm a network change with a mixed result.

Native changes stay disabled pending installed qualification, exclusive access, independent rollback and recovery evidence (OL-091).

## D-150 Compare destination resources without sending guest requirements

**2026-12-22.** The existing signed VM host reply may include two optional measurements in whole MiB. One estimates available memory. The other measures space on the selected writable ext4 pool. Read the held mount with its device and mount identity checked on both sides of the measurement. An absent measurement is unknown. A measured zero is a shortage.

Round availability down and round every virtual disk up separately. Require a complete set of independent, supported disks before summing them. A mismatch between running and saved definitions prevents an estimate from those inconsistent observations. Distinguish the memory needed by a running guest from a later boot of a stopped guest.

The source administrator sees estimates, including how much more memory or space would be needed. No per-guest requirement travels with the request. Recheck both the local login and destination inventory permission. Exclude these observations from copied reports and persistent browser data. Actual mappings, overhead, reservations, exclusivity, continuity and ownership remain separate checks. No VM action is enabled.

## D-151 Recheck the evacuation assignment before each new move

**2026-12-22.** An evacuation first checks all candidate workloads against the destination together. Loading a fresh profile and choosing a fresh power state when each workload reaches the front of the queue could silently change the assignment. Preserve the workload, source, destination, ownership epoch, transaction, LXC stopped intent and both placement decisions in memory during this execution. Compare the local profile with the one used for the inventory. A dashboard preview is advisory. Starting an evacuation always creates a new set of checks.

The destination includes a revision in its signed placement answer. It covers the offer, its own profile and mapping, the incoming link approval and the ownership record. The source binds the destination name and MAC, its own mapping and approval, the LXC backup observation or the running Compose definition and layout. Reject a missing or ambiguous revision on the new batch path. Earlier sources can still read the capacity fields. Upgrade both nodes for these checks.

Repeat placement before fencing each new workload. Recheck local state after the reply. Available memory and storage are measurements, so require enough room at each step and allow the values to fluctuate. No capacity reservation is held on a peer. A refusal leaves completed transfers in place. The interrupted transfer path continues using the original durable handover record. This adds no automatic takeover or recovery from a reverted ownership ledger.

## D-152 Reconcile mount reports before classifying a disk

**2026-12-22.** An unused parent of a mounted partition can have an empty list of mount points. Support both `[]` and `[null]` only after confirming the kernel reports no mount for that device. Missing, null, mixed and conflicting arrays stay unverified. Compare the selected disk and its sole eligible partition independently.

Use the complete [lsblk mount-point list](https://man7.org/linux/man-pages/man8/lsblk.8.html) and the local [kernel mount table](https://man7.org/linux/man-pages/man5/proc_pid_mountinfo.5.html). Compare device numbers and every reported target. Require a filesystem root at the selected pool and reject stacked targets. Keep paths private. A matching registration with additional mounts or missing hardware identity can explain why the existing filesystem needs inspection. Neither case yields a verified mount receipt or permission to initialize a disk.

A plain, unshared registration can omit the key-file creation option or explicitly disable it, as the MOS pool form does. Require literal false when present. Unknown options and other values block the match. Recognizing the form does not affect mount or disk requirements.

These observations cover the current mount namespace. Independent checks of host assignments, storage exclusivity, physical identity and recovery remain necessary before any host change.

## D-153 Retain evidence of the exact VM process exit

**2026-12-22.** A transient ownership lock conflict used to discard an observed exit. A later check cannot reconstruct that evidence from the absence of a guest. Keep the kernel handle until the observer has made a single attempt to record the exit. Wait up to two seconds for the original private lock using bounded, cancellable backoff. Recheck the lock identity, current admission, original boot catalog file and process exit under that lock. Never repeat the verification callback or replay an uncertain write. The synchronous launch path still returns immediately on contention.

For qualification, run observation separately from the requesting process. Accept one name on a dedicated private anonymous pipe. Send only fixed progress messages, without waiting for a reader. An attachment notice follows two successful checks of the running guest. A recorded exit still requires an independent stopped review. Neither status message can release a reservation.

The separate binary is excluded from release packages. A disconnected requester and a restarted supervisor have different failure modes. Loss of the observer itself, an exit before attachment and real service ordering remain open in OL-092.

## D-154 Distinguish an untagged bridge from a tagged uplink

**2026-12-22.** An untagged segment requires its own operation. Keep a VLAN in the range 1–4094 for a tagged request. Changing the attachment invalidates the review. Both operations require the same independent confirmation and rollback checks. Limit proposed MTUs to 576–9000. A move must never substitute one attachment for the other.

Read the saved interface list without invoking the settings route. Compare it across two live observations. Check the selected MAC, port name, addresses, MTU, memberships, saved VLANs and name conflicts. Keep the original settings private. A missing file, conflicting assignment or changed link cannot identify a spare port. Even an otherwise suitable preview cannot establish switch configuration or exclusive use.

The pinned mos-api source at `d4455cf3b754`, `src/services/mos.service.js` lines 2748–2756 and 3042–3140, reconciles interfaces during a settings read and can save the result. Lines 3311–3330 drop members without a matching bridged interface. Lines 3399–3406 and 3452–3460 validate MTUs. Lines 3514–3544 update settings and LXC defaults, restart networking before arming rollback and may update web access. The rollback timer and backup are held in memory, lines 2197–2248. The mos-rootfs networking script at `a4f919d27175`, `rootfs_files/etc/init.d/networking` lines 412–425, 455–483 and 536–567, handles physical bridge members and VLAN interfaces separately.

The mos-boot-files template at `6df5bb4d41a9`, `config/network.json` lines 2–14, can omit the status and VLAN list. The same mos-rootfs script lines 273–290, 408 and 536 can add a MAC and use defaults for the omitted fields. Report an existing address assignment even on that older form. Missing fields never qualify a spare port.

These source observations do not establish installed behavior. Prove that the intended tagged layout persists through reconciliation and restart. Qualify rollback outside the affected service and verify management, peer, storage and guest paths before enabling a native provider.

## D-155 Revoke access after a live VM worker exits

**2026-12-22.** Cancellation can run a cleanup handler. An abrupt process exit leaves the kernel lock free while a traversal or creation grant may remain. Treat those facts separately from VM ownership and native job state.

Before opening access, sync a private record and its service-owned parent. The record contains a digest of the request, reviewed plan, role, local account and original identities of the parent, job directory and record itself. The service-owned parent protects the record. A digest alone provides no authentication. Keep it outside the directory writable by the receiver. Either surviving name blocks a fresh attempt.

A local helper checks the current boot catalog and takes the original directory lock without waiting. It accepts the exact grant, the same grant with a cleared mask, or the verified private result of an earlier revocation. Leave every name in place. A different plan, unknown permissions or substitution requires investigation. A live worker still revokes on its pinned directory if a name changes.

Only the original worker with independent native release and verified socket identities may remove the two names, empty directory and finally the record. An interrupted worker cannot establish that other clients disconnected. No automatic restart, deletion, handover or installed recovery service follows from this check.

## D-156 Detect competing writers on the stopped VM source

**2026-12-22.** A writer can keep a file open without taking the advisory lock or changing a byte. Require a Linux read lease on the pinned source disk before blocking starts. Take fresh leases for measurement, export and the final handover check. An unavailable lease blocks the operation. Keep the advisory lock, metadata comparison, registration, ownership checks and independent native exclusion.

A competing open or truncation can break a lease. Subscribe to notifications only while a lease is in use. Check the individual descriptor before invalidating a reader, so a conflict on a second disk does not disrupt the first transfer. Cancel the affected reader before releasing the writer. Also check the lease around each read and before returning a decision. A committed grant can replay unchanged after a lost reply.

The [Linux lease interface](https://man7.org/linux/man-pages/man2/F_SETLEASE.2const.html) reports the pending break through `F_GETLEASE` and permits forced removal. [Go signal handling](https://pkg.go.dev/os/signal) allows each active operation to stop its own subscription. A lease gives no protection between operations or across process loss. No installed VM controls follow from this change.

## D-157 Guard the installed VM disk until the local decision completes

**2026-12-22.** A successful transfer only proves the received bytes at that point. At installation and recovery require a new read lease for the exact completed file. Check the staged name, inode and marker before syncing the receipt and immediately before the no-replacement rename. Keep the original descriptor through every permission change and verify the installed bytes, receipt and registration.

Require a new lease during acceptance. Recheck the final name and the recorded identity after a blocking approval before the ledger can make the destination the owner. During direct return preparation also hold the original retained file and verify that its registration still matches. A failed read or changed approval cannot trigger a start.

The [Linux lease](https://man7.org/linux/man-pages/man2/F_SETLEASE.2const.html) follows an open file description. Protect the containing directory independently against changes between a name check and a rename. The in-progress download has its own private marker and prefix checks. This decision covers completed files. It does not establish native writer exclusion.

## D-158 Arm an independent supervisor before submitting a bridge

**2026-12-22.** Keep network rollback independent of the requesting browser, the agent, MOS API availability and workload storage. Under the native writer lock, stage a durable original configuration and an exact description of the proposed result. Bind the operation to the approved receipt, boot, prior revision and target. The separate supervisor has no permission to submit a network change. Its only native effect is to fence the attempt and restore its own reservation.

Before signaling readiness, arm a two-minute absolute [Linux boot clock timer](https://man7.org/linux/man-pages/man2/timerfd_create.2.html), write and sync a private record and sync its directory. Count suspended time. The provider must supply an independent, persistent directory for each operation. Use an exclusive [directory lock](https://man7.org/linux/man-pages/man2/flock.2.html) and separate create-only records for arm, confirm and restore. Checksums detect damage and role substitutions. The directory and the provider protect integrity. No login or native network configuration belongs in these records.

The original control session alone can ask the live supervisor to keep the change. Require the durable confirming state, exact candidate revision and new checks of management, peers, storage and the selected segment. A slow probe cannot extend the deadline. An interrupted supervisor forfeits the confirmation window. Recovery may restore the exact reservation, including cancelling a late submission. It cannot apply or confirm. Any conflicting or unreadable decision needs inspection. Verify the original paths after recovery, even if the provider reports no effect.

Local process tests use a simulated provider. Qualify independent startup, storage, local communication, authority over other native writers, reboot recovery, persistent MOS behavior and all four paths on real equipment under OL-091. No provider or supervisor is installed. No change is available through Move.

## D-159 Show the active storage layer only on local request

**2026-12-22.** Inspect a selected setup pool before saving it, or check the current identity, tasks, plugin transfers, logs and native LXC folders. Keep the result on the local administrator screen. Require a second check of the MOS login before returning it. Keep it out of health, peer responses, copy, audit and exported reports. Record no paths or device identities. Never open a key file to check protection.

Compare the pinned writable ext4 mount with its [kernel mount record](https://man7.org/linux/man-pages/man5/proc_pid_mountinfo.5.html) and block number. Require the same child directory under that mount after the observation. A simple disk or partition without a mapped layer is reported as direct within MOS. It may live in an encrypted outer system. A LUKS2 result needs matching live mapper metadata, one full-length crypt target from [dmsetup status](https://man7.org/linux/man-pages/man8/dmsetup.8.html) before and after, and [cryptsetup status](https://man7.org/linux/man-pages/man8/cryptsetup-status.8.html) for the same active mapping. Recognize only the tested AES-XTS status forms. Never request a table, key or debug dump. Unknown stacks, missing tools, errors and changing evidence have no positive result.

Use a bounded, on-demand observation. This does not establish protection of individual content, recovery keys, backups, guest disks, lower storage layers or future writes. The result is advisory and grants no move, mount, unlock or other authority. OL-089 still requires positive native evidence, unlock and recovery checks and an enforceable policy against downgrades.

## D-160 Keep the LXC storage requirement through handover and recovery

**2026-12-22.** Check the active source workload pool using D-159 for a new LXC plan, placement, preview and move. Refuse an unknown source. A supported encrypted source requires the same verified storage class on both workload pools and both plugin state directories. Transfer files use the workload pool. The portable template uses the state directory. Keep the independent path, mount and network checks. No new permission to unlock a volume or change host settings.

Carry only the requirement and its acknowledgement in signed placement messages. Use separate protected routes, including when a network label is present. A server that does not recognize the route cannot trigger a less restrictive retry. The existing archive request is restricted to the paired destination and transaction in the fenced record. A direct source keeps the old encoding. An old source cannot originate this guarantee.

Save the requirement in the local profile at preparation. Bind it to the reviewed placement and the evacuation grant. Versions 5 and 6 of the ownership record require protected running and stopped LXC transfers respectively. Readers that only understand older versions must refuse them. Recheck before fencing, during export and import, at handover, during installation and before confirming activation for retained data removal. An interrupted move keeps its grant. Refuse a weaker return move even if the original device was replaced.

This protection depends on trustworthy hosts, an accurate kernel and storage remaining stable between checks. It does not convert or secure direct disks. Other data paths including Compose, VMs, logs and backups need independent checks. OL-089 requires actual encrypted mounts and interruption evidence.

## D-161 Preserve verified storage for Compose data and permission files

**2026-12-22.** Apply D-159 and D-160 to Compose. Resolve each declared source volume through Docker and verify the actual directory against the open pool mount before measuring it or preparing a project. A bind alias must resolve to the same folder on that pool. The native planner and runtime still check AppData, bind mappings, volume ownership and permitted settings. A protected pool requires verified active LUKS2 for the workload pool and state directory on each side. Check again before redeployment, transfer and activation. Use separate signed requests and a version 7 grant for a protected running project. Refuse a change of workload kind, unverified source, weaker registration or downgraded retry.

Keep the template and start permission under private directory descriptors. Check existing files through [openat2](https://man7.org/linux/man-pages/man2/openat2.2.html), an exact owner and mode, one link and a bounded comparison. Accept a read-only permission left by a successful activation. Install a new file using [renameat2 with RENAME_NOREPLACE](https://man7.org/linux/man-pages/man2/rename.2.html). Keep native data and peer-facing errors separate.

A destination without loopback inventory refused a Compose plan in the evaluator while the display still listed every check as passed. Surface that refusal and fail a plan or recommendation on any additional refusal the current client cannot explain. Do not echo the unfamiliar text.

This covers the supported project layout on a single workload pool. It cannot establish protection for a separate image cache, backups, exported copies or the underlying hypervisor. Verify native encrypted storage, runtime permissions, repeated registration, recovery and mixed versions under OL-089.

## D-162 Verify the storage behind a stopped VM

**2026-12-22.** Each server checks the pool descriptor it already holds for the disk or authority directory. Apply D-159 on that descriptor. Independent local approval selects direct or active LUKS2 storage. Unknown protection blocks registration. Include the result in the disk, staging directory and authority bindings. Boot catalog version 2 requires encrypted backing and cannot be loaded as version 1. The immutable directory check on a pool owned by another account remains a separate requirement.

An encrypted source requires a protected VM intent. Verify that choice independently during enrollment, include it in the existing transfer commitment and require active encryption on the receiving server before writing. Preserve the requirement in authority version 8 on restart and direct return. A direct source can use an encrypted destination, whose next outgoing move must use a protected intent. The local storage observation stays private.

These checks cover a single disk and its local authority on the same pool. They do not certify the hypervisor, snapshots, unrelated logs or backups. The live protocol needs a separate reviewed storage requirement. No launch hook or VM transfer provider is installed by this decision.

## D-163 Retain protection through a live handover

**2026-12-22.** The two storage choices are part of the independently reviewed live plan and the existing authenticated memory, disk and decision channels. Direct storage on both servers keeps the previous encoding. A direct source may use an encrypted replica. An encrypted source requires active encryption on both servers. Persist upgrades as authority version 9 and fully protected moves as version 10. A cancelled copy restores the original owner and the prior storage requirement. A retry on the same reservation needs the same storage choices.

Compare the local choice before opening native endpoints, while checking each running process and when reserving the replica. Repeat the catalog and pool check on completion, when the source may already have exited. The original registration and a fresh disk are both required for a direct return. After an upgrade a return to the old unencrypted disk cannot meet the requirement. Preserve the requirement when switching between stopped and live moves.

These checks cover the supported full local replica. A shared writer still needs a qualified independent fence. Native launch interception, the live engine, CPU compatibility, network continuity and failure testing remain release gates.

## D-164 Recognize MOS XML editor metadata without importing extensions

**2026-12-22.** The MOS editor marks a saved definition with a namespaced configuration element, an edit flag and a UTC timestamp. Recognize only that exact structure under one top-level metadata element. Reject unexpected attributes, extensions and invalid times. Apply the same check to inventory, inactive registration, launch callbacks and active observations. Keep the timestamp private. Include it in the local registration, compare it against the running definition and omit its value from the portable comparison. The marker itself must agree.

Use the same named CPU check in registration, inventory and read-only comparison. A host alias in a custom CPU element cannot establish a portable model. A matching model name alone cannot qualify an actual running CPU. These checks neither change a domain nor permit a VM transfer.

## D-165 Check standalone Docker bind storage and image overrides privately

**2026-12-22.** Require the selected MOS template and all runtime bind mappings to agree before inspecting dedicated application directories. Check their identities and the actual pool with D-159, reject links, overlapping subtrees, secondary views and descendant mounts on any device. Repeat before returning the report. Read kernel mount fields by ASCII space so other whitespace in a directory name cannot move a path into another column. Keep filesystem details local. This observation cannot exclude a separate mount namespace, a later change or an independent start.

Ask the local Docker CLI only for counts of environment and argument entries and presence of a user, working directory or health check. Compare with the exact local image identified by the pinned digest. A difference requires review. Missing observations cannot stand in for zero and matching counts cannot prove equality. Never put private values or their hashes in a finding. Keep the source check read-only and standalone transfers disabled.

**OverlayFS follow-up.** A Docker change listing can advance the change times of the writable layer parent and its matching initialization layer parent. Verify the same parents, ownership, permissions and link count and require the merged directory to be absent on both sides. Permit only those two timestamps to vary across the listing. Require the data directories, ordinary image layers and mount destinations to remain identical throughout. Check the full identities and every change time again after the last container and storage reads. A changed observation discards the report.

## D-166 Reserve time for signed placement answers

**2026-12-22.** Start the three-second placement timeout before reading local state. At the start of the peer check, give one reachability observation half of the time remaining under the earlier of that limit and the caller's deadline. Use the parent request for signed tag reads from the peers that answered. A missing, failed or inconsistent observation cannot establish reachability. A cancelled read cannot add a late tag result to the view. This changes no rule, ownership decision or start permission.

Check deadline allocation separately from signed responses after observation expiry. Keep the test through the split network process with one server silent and its 3.5 second bound.

## D-167 Preserve placement restrictions on damaged settings

**2026-12-22.** Only an absent entry in an accessible private directory provides the empty first-use default. Reject ambiguous records, unknown versions, invalid tags, unsupported rules, unexpected file types, aliases, extra links and broad permissions. Recheck the directory and original object before replacing a setting. Serialize saves, write a new private file, sync its contents and directory and verify the new name. An update must preserve a damaged record for recovery. A fully removed entry or an older copy restored along with state still requires independent recovery evidence.

Use one placement result for the entire saved rule book. Damage could hide any workload's restrictions. Block new moves, previews, recommendations and evacuation decisions while these rules cannot be verified. Preserve the existing recovery path for an accepted handover. A destination that cannot verify tags may still host an unrestricted workload. An avoidance rule requires a complete list to establish that a forbidden tag is absent. Treat an ambiguous signed answer as unavailable.

## D-168 Bind live review to a specific launch and receiver revision

**2026-12-22.** A proposal identifies the request, initiator and complete intended plan with a blank review field. Independently measure the admitted attempt, boot invocation and disk binding at the source and the new registration, authority revision and any retained registration at the destination. Each role must supply a current local qualification and recheck the native conditions under the ownership lock. The receiving check may create the empty lock used to serialize a first arrival. It cannot create an owner or reserve a disk.

Derive a common reference from the proposal and both measurements. Compare it with the independently approved plan before accepting either transition. Repeat the original attempt and revision checks under the ledger lock. A fresh attempt, cancellation, changed host evidence or different disk invalidates the result. A lost reply uses the existing durable recovery path. The reference grants no permission by itself. Native host checks, authenticated agreement, durable administrator approvals and real process supervision are still required.

## D-169 Recheck both local observations before live reservation

**2026-12-22.** Derive the source measurement from the current admitted process, boot catalog contents and file identity, local qualification and guest registration. Repeat the running and persistent definition checks, runtime disk observation, process lifetime and qualification before and inside the ownership transition. A new PID, recycled process ID with a different start time or replaced catalog needs another review.

Bind the receiving disk and any retained disk to one local boot, runtime group and pinned ownership directory. Check for writers with a Linux read lease on each disk during measurement and reservation, including while the ledger is locked. Require separate native exclusion throughout these operations. Release the leases before a native writer could begin. An error after persistence suppresses the reply and leaves the original record available for reconciliation.

Use the reviewed reservation for the live receiver. Keep prearranged reservations in lower-level tests. Neither the local qualification callback nor native exclusion has a production provider. Independent, continuous protection and native host qualification remain prerequisites for enabling the feature.

## D-170 Authenticate a live review separately from a handover

**2026-12-22.** Give the proposal its own application protocol, TLS exporter context and role-specific signature inputs. Authenticate the complete common intent before exchanging measurements. Resolve the local identity and both permission revisions independently, including a distinct initiating dashboard where applicable. Include those revisions in each local observation. Revoking and restoring access requires another review.

Exchange only fixed-length measurements and references. Check the local placement before and after the peer's response and recheck permissions on completion. Consume the connection once, including a failed attempt. Release local locks, process handles and leases before waiting for another host. A missing acknowledgement may leave an inert reference at one end.

The trusted worker must separately supply an approved plan and a current authorization check for the exact order. Recheck that decision under the local transition lock and on the authenticated reply and data channels. Neither a review nor an offer dispatches a live job. Durable task integration, recovery and native qualification remain open.

## D-171 Require a protected decision for each live VM worker

**2026-12-22.** An authenticated agreement can open a local confirmation opportunity for the exact task, principal, review and current session. Limit it to one attempt and five minutes. Recheck the native placement and current authorizations before confirming. Use the same pinned file checks as stopped transfers with separate filenames and a live record protocol. Only the measurements and decision hashes are stored in the local files. Bind the result to the boot, private directory, enrollment, link revisions and local host qualification.

Store the immutable order before the replaceable decision. An incomplete order never authorizes a channel. The worker must present an independently retained revision and the original task and principal on each restart. A changed session requires fresh authentication. The running and empty disk observations guard new offers and reservations. Recovery of a previously committed reply must remain possible after the source exits or the receiving disk changes contents.

An exact local withdrawal can replace only its own generation, even when peer access has already ended. Preserve the withdrawal record. A new request needs fresh agreement. A missing or damaged record prevents reopening a decision. Loss of a confirmation reply or failure while saving the task revision requires reconciliation. These records still need a production task authority and native enforcement.

## D-172 · A live VM task keeps its identity when dispatch is uncertain

**2026-12-22.** Allocate the local task ID before confirmation. Store a canonical request, the selected plan, the proof of the local administrator, the initiating member's permission revision when applicable and the local decision revision in the private queue. Keep the original measurements in protected VM storage. A repeated submission must match the complete input. A lost reply can be resolved using the request and plan without disclosing the decision. Recheck the running row, mounted queue, worker lifetime and input at use. Publish only fixed progress and error messages.

A running worker lost at restart may already have issued a native command. Convert the operation to reconciliation under the same ID. A first worker that proves it never attempted the move may report a final refusal. A worker that cannot establish the outcome leaves an interrupted reconciliation, even after a subsequent refusal. Do not spin, silently forget the task or replay the transfer. Keep the task in maintenance and host change checks and in the affected peer previews. An explicit retry matches the current interrupted entry and can only request another inspection. Native dispatch and its user interface remain disabled.

## D-173 · A recovered worker can inspect a live VM handover

**2026-12-22.** An approval belongs to an interactive administrator on the participating host. A peer or a third dashboard may initiate the request through a workload grant. Neither may confirm this host's decision. The reviewed intent must be found independently on this host. Check the role, grant revisions, maintenance on arrival, host qualification, account, active worker and original request. An intervening lock invalidates the current operation. A restarted worker must establish a new session for the same account.

A fresh worker can receive a transfer handle only for its own approved task. For reconciliation open the verified local decision and its ledger in the same held directory. Require the exact plan, storage class, disk binding and registered workload. A source needs the final grant and recorded confirmation. A destination needs the recorded running receipt. Check actual guest state independently, then reread the decision and the receipt. Missing or changing evidence keeps recovery open. There is no automatic second dispatch. The shipped agent installs no live host adapter. These interfaces are private and native qualification is still required.

## D-174 · Persist a non-runnable local task before saving live VM approval

**2026-12-22.** The protected host decision and the task queue live in different stores. Save the task first in a confirming state with no decision revision. A worker must reject this input. The pending decision is visible when checking maintenance, peer removal and host changes. Verify the reservation at each approval check. Make the task runnable and publish the approved revision in one database transaction.

On interruption, never treat a review, an order file or a lost response as consent. A local administrator may explicitly recover a saved decision for this same account, request, task, host and placement. Recheck the current permissions and both protected records. If the decision is missing or stale, the task stays on hold. The original local administrator may close a held task even after losing dashboard access. This preserves the protected files and consumes the request ID. A late release cannot revive the cancelled entry. A task already released to the worker follows D-172 and D-173 instead.

## D-175 · Close an undispatched live VM offer only on verified evidence

**2026-12-22.** A destination may decline an authenticated offer under the same placement, consent, storage, exclusion and retained disk checks as a reservation. Only one decision can consume this measurement. The cancellation goes straight into the ledger. No usable slot is published. A lost reply can be read back from the same local record. Keep each reply type distinct even under explicit Go conversions.

Before accepting the destination's cancellation the sender must independently observe the same guest, current authorization, exact offer and pre-dispatch revision. Save the decision with the original run and preserve its earlier ownership record. Only the destination can send the cancellation. An exit ends the evidence that the source was still running. A verified stop or a new offer retires this cancellation. A local inspection compares the exact reply and its role before and after checking native state. It cannot establish what the other host has already observed.

No timeout, unconfirmed withdrawal or transport error implies cancellation. A job dispatched to the native engine requires separate proof about the job and receiver. Keep the production engine disabled until the independent checks and recovery paths have been qualified.

## D-176 · Require an independent local result before settling a live VM task

**2026-12-22.** Both the initial worker and a restarted inspector need a durable receipt, independent native evidence and an unchanged second reading. Match the local administrator, request, task, host, plan and approval revision. Hold the verified result only for the lifetime of this worker. If its final check fails or the process exits before saving the result, inspect the same task again. A worker returning without an error cannot complete a live VM task by itself.

Check the exact input, actor, operation, request and task creation time in the transaction that records the outcome. An ordinary cancellation cannot terminate a running move or remove the obligation to reconcile it. Report a verified cancellation for this server separately from a completed move. One server cannot attest to the other server's observation. A source whose original guest exited needs investigation even if the destination already declined.

## D-177 · Bind live VM replies to the protected registration

**2026-12-22.** A worker supplies a connected stream, the expected reply type and its current local operation. Resolve the ledger through the same private directory descriptor as the approved decision. Hold that descriptor until the exchange ends. Read the exact local guest, bytes, binding and storage choice. Keep the channel settings private. The peer cannot choose the local ledger or give this host permission to send.

Never hold the ownership lock across network I/O. A slow peer must leave the independent exit observer able to update the guest record. The transport authenticates the two endpoints and checks their current grants. After the stream closes, recheck the protected decision before handing the message to its consumer. Losing permission at that point discards the result even if the transport was acknowledged. Resolving a lost reply requires examining durable state. A transport acknowledgement alone grants no authority to act.

## D-178 · Separate live VM control messages from stopped transfers

**2026-12-22.** Keep version 1 of the signed relay for stopped VM traffic. Require explicit local support for version 2 at both ends of a live review or reply. A single worker can wait on each server. Check the current grant, host and worker around the join. Consume one ticket after both peers find the same reference and protocol. Require a canonical signed answer with the requested version and reference. Limit that answer to 160 bytes and each live control stream to 64 KiB in either direction. Memory and disk contents require separate channels.

Derive the reply reference from the proposal, approved review and message type. The approved operation selects the direction. A reference gives no authority to change ownership. A restarted inspector has no connector. Keep one closed reference, peer, mode and original join deadline so that a delayed lookup for the opposite mode can fail promptly. A new active worker always takes precedence. No socket or ticket survives for this purpose.

## D-179 · Require a local decision before comparing live VM placements

**2026-12-22.** Accept only a request ID in the local controller. Read the approved intent on this server with the current administrator's account proof. Preserve the initiating dashboard and participant grants, local identity, unlocked session, destination maintenance check and host qualification. Reject a pending or earlier task for the same request. A held confirmation needs its own recovery action.

The first conversation uses a reference derived from the approved proposal with a purpose separate from all later replies. Claim the single attempt before asking for a connection. Close a refused stream even if the connector returned it with an error. Each side measures its own placement twice. Verify the local request again before releasing the short-lived ticket. Confirmation remains a separate local action on each side. A failed review never schedules a transfer.
