# Open loops

Follow-ups, unknowns and decisions waiting for the maintainer. "Conservative choice" is what the code does until the loop closes. Mark a loop closed with the date and the evidence; do not delete it.

## Waiting for the maintainer

| ID | Question | Conservative choice now |
|---|---|---|
| OL-007 | Does the agent run as root in 0.0.1? | Confirmed for the foundation on 2026-12-01. Privilege separation was built on `main` on 2026-12-05 (D-026); its proof on real servers is tracked as OL-029. |
| OL-008 | Which Git identity do the commits carry? | The maintainer approved the existing noreply identity for the foundation build on 2026-12-01. |
| OL-009 | When to open a discussion with the MOS developers about NodeControl and the use of "MOS" in the name. | Described as unofficial throughout. |
| OL-014 | Whether NodeControl becomes a RAIDEN instance later or keeps the lighter records style. | Lighter style, as in the maintainer's other repositories. |
| OL-015 | Adding NodeControl to the maintainer's workspace map. | Not touched (not this task's to do). |
| OL-033 | A "NodeControl" entry in the MOS sidebar. The sidebar is a fixed list in mos-frontend with no plugin hook (`src/layouts/AppShell.vue` L256 to L281 at tag `0.1.350`, commit `3b01f46435b5773d49cbfe8f1d99c4d7be7bc6c6`). It needs an upstream change: for example, MOS listing installed plugins that ask for it in their manifest. Whether and when to propose that to the MOS developers is the maintainer's decision; it belongs with OL-009. | No issue or pull request opened. The plugin never modifies the host page. Entry points are the Dashboard card and **Plugins → MOS NodeControl**. |

## Needs a real MOS node

| ID | Unknown | Conservative choice now |
|---|---|---|
| OL-001 | Side-loading by extracting the release tarball into `/boot/optional/plugins/` has been inferred from the boot script, not tried. | Documented as unverified. |
| OL-002 | State directory `/boot/optional/mos-nodecontrol`: is another `/boot/optional` entry treated specially by MOS? Which filesystem backs `/boot` (FAT cannot enforce mode 0600 on the private key)? | The agent warns in its health output when it cannot enforce 0600. The key is never moved or copied elsewhere. |
| OL-003 | The exact shape of `/etc/mos-release.json`. Only how the MOS API parses it is known. | Both nested and flat layouts accepted; anything else is "unknown" and the agent refuses to start. |
| OL-004 | A failing `pre_install` does not stop an install (read from source). Confirm on a node, and confirm what the operator sees. | The version gate is repeated in `install`, `mos_start` and `plugin_update`. |
| OL-006 | Which user MOS's query API runs commands as, and whether it can reach the agent's mode 0600 socket. | `nodecontrol-ctl` reports "stopped" with the connection error when it cannot connect. |
| OL-010 | `page/vite.config.js` follows the overall shape of the reference plugin's build, which is GPL-3.0. Nothing was copied, but the maintainer should confirm that is acceptable or ask for a rewrite from the build tool's own documentation. | Left as is, flagged. |
| OL-011 | Order of the plugin boot step relative to the LXC and storage init scripts; where `mos_start_after_services` is called from; what `mos_osupdate` is called with and when. | The agent depends on neither network nor pools; `mos_osupdate` only reports. |
| OL-012 | The mos-api commit read is repository head on 2026-11-30, not necessarily the code in a 0.6.3-stable image. | Sources cited by commit; re-check against a node's installed code when one is available. |

## Discovery acceptance

- Capture sanitized successful and error responses for MOS LXC, Docker, Compose and pool reads. Verify admin-only query access on the installed MOS image.
- The maintainer deferred local MOS write authority until read-only discovery passes on MOS.
- Validate three-node enrollment, revocation, signed invitations, key storage modes, LAN startup and the dashboard in the real WebUI.

## Engineering follow-ups

| ID | Item |
|---|---|
| OL-016 | The operator supplied the 0.0.2 page on MOS. The 0.9.0 page rendered in local Firefox with a simulated MOS host. Pairing and migration on the current MOS build still require guest evidence. |
| OL-018 | MOS's source-tarball limit is 10 MB. Keep the repository small; check `git archive` size before each release. |
| OL-019 | `settings.json` is not copied on update, so settings added later never reach existing nodes. Every key must stay optional. |
| OL-020 | arm64: only a cross-compile check exists. A release needs exactly one `.deb` per architecture; the 0.0.1 release is amd64 only. |
| OL-021 | Reproducible builds: two builds from the same commit should give identical `.deb` and tarball hashes. Checked once locally (see `docs/DEVELOPMENT.md`); not enforced in CI. |
| OL-022 | The `sed` fallback for reading the MOS version (used only without `jq`) is best effort and assumes one `version` key per line. MOS ships `jq` (the boot script uses it). |
| OL-023 | Multicast discovery on real networks: virtual bridges and switches with IGMP snooping may drop the announcements. Not testable locally. Record on real servers whether the list fills by itself or only after **Scan network**. **Lab (2026-12-05):** on three test servers, each a virtual machine on a different host, every server listed the other two within seconds of starting. Whether any row needed **Scan network** was not recorded with certainty; physical switches with IGMP snooping are still untested. |
| OL-024 | The UDP multicast socket code (`agent/internal/federation/multicast.go`) has no local test, because tests may not open sockets. First real run is on the test servers. **Lab (2026-12-05):** the multicast code ran on the three test servers from 0.9.9 on and every server heard the other two (see OL-023). |
| OL-025 | Whether MOS 0.6.3 filters or already uses TCP or UDP port 9443, and whether its notification socket accepts the pairing notice, is unconfirmed. The notice is best effort; pairing does not depend on it. **Lab (2026-12-05):** port 9443 is usable between MOS 0.6.3-stable servers (pairing and metrics ran over it). The notification was not observed either way. **2026-12-05:** Manage → Notifications has a **Send test notification** button (D-030) that makes this a one-click check on a real server; still open until seen. |
| OL-026 | A server whose LAN address changes after pairing (DHCP) keeps its old endpoint in the other servers' registries. It must be removed and paired again. A later version could let enrolled peers update each other's endpoints. **2026-12-05: built** (D-028, [PAIRING.md](PAIRING.md) "Address changes"): the moved server tells the others and they follow after checking the new address; tests in `federation/endpoint_test.go`, `privsep/endpoint_test.go`, `agent/split_address_test.go`. Left for the lab: change one test server's address (new lease or a manual change) and see the other two follow and the Activity entry appear; check which address a server with several LAN addresses picks. |
| OL-027 | Introductions link the newcomer only with the direct peers of the two servers that paired, and Remove does not spread. Joining two existing groups needs extra direct pairings. |
| OL-028 | `peers.json` is now version 2; 0.9.8 and earlier cannot read it. A downgrade below 0.9.9 on a paired server needs the pairings removed first. |
| OL-030 | Pairing lock: built in 0.9.11 (per server, off by default). Open: try it on real servers; decide whether a server should lock itself automatically some time after its last pairing. **Lab (2026-12-05, 0.9.13):** on a real server **Lock pairing** showed the locked state, removed the Pair buttons, left existing links working and was still locked after a reboot. Not yet tried on real servers: a locked server refusing a request from another one (automated tests only). |
| OL-031 | Audit entries for pairing events (who approved which fingerprint, when), endpoint updates between paired servers, and an optional longer code: planned hardening, see `docs/SECURITY.md`. **2026-12-05: the audit part is built** (D-027, the Activity view; tests in `agent/internal/audit`, `federation/activity_test.go`, `agent/split_activity_test.go`). Still open: endpoint updates and the longer code. |
| OL-034 | The Dashboard card relies on mos-frontend loading `./Widget` from plugins whose manifest has `widget: true` (read at tag `0.1.350`). Which frontend version MOS 0.6.3-stable ships, and whether it has this, is not verified. If it does not, the card is simply absent and the page is unaffected. Check on a real server and record the frontend version. **Lab (2026-12-05):** not yet recorded whether the card appears on MOS 0.6.3-stable. |
| OL-035 | **Finding, not changed:** `nodecontrol-ctl metrics` is gated like the existing read-only queries (`status`, `peers`, `workloads`): no administrator session. In the mos-api source read, the plugin query route carries no role check of its own (`src/routes/plugins.routes.js` L152); whether router-level middleware limits it to administrators was not established. So a signed-in non-admin MOS user may be able to read cluster metrics, as they may already read status and the peer list. Measure with a non-admin account on a real server (roadmap step 2), then decide whether all read-only queries should require the sealed administrator session. |
| OL-036 | Metrics history lives in memory and is lost on agent restart, by design for 0.9.x (no boot-disk writes). Persistence on the selected pool is an after-1.0 idea in the roadmap. **Closed 2026-12-05 for the persistence part** (D-031): history is saved to the selected pool and restored at start (`metrics/history_test.go`, `agent/history_test.go`). A server without a pool still keeps history in memory only, by design. Seeing it survive a reboot on a real server is tracked in OL-045. |
| OL-037 | Metrics on real hardware: sensor names on the test servers, pool detection against MOS's own pool list (unusual mounts under `/mnt/`), physical-interface detection with bonds or bridges, and the sampler's CPU cost on a NAS-class processor (measured only on the development machine). |
| OL-029 | The peer listener and the discovery socket ran in the root agent until 0.9.14. **Built on `main` (2026-12-05):** they run in an unprivileged network process ([PRIVSEP.md](PRIVSEP.md), D-026). Open until seen on real servers: the process really runs as user 60931 with `NoNewPrivs: 1` (`grep -E 'Uid|Gid|Groups|NoNewPrivs' /proc/<pid>/status`), discovery and pairing still work from that user, MOS boots and stops cleanly with two processes, and an update from 0.9.14 keeps identity and pairings. |
| OL-052 | With privilege separation the main process reads other servers' answers through the network process, so a network process that has been taken over could make up a paired server's answers, including during a move ([PRIVSEP.md](PRIVSEP.md), "What a takeover gives"). Not worse than before (the same takeover used to give root), and this server's own authority record, fences and start gate are out of its reach. Closing it needs control answers signed by the other server's main process: a protocol change that 0.9.14 peers cannot speak, so it needs the maintainer's decision. |
| OL-038 | The plugin supports a fixed list of MOS versions (`0.6.3-stable`; `0.6.4-stable` added in 0.9.14 after the test servers were updated): every hook and the installer refuse any other. A MOS system update to a newer version therefore stops the agent at the next boot until a release adds that version (`mos_osupdate` only reports). Each new MOS release needs: a look at what changed in the interfaces the plugin uses, the version added to the supported list (`functions`, `agent/internal/mos`, `packaging/windows/install.sh.in`, `tools/preflight.sh`), and a release. 0.6.4: public sources checked (`docs/mos-platform-notes.md`), run on a 0.6.4 server pending. Moves between a 0.6.3 and a 0.6.4 server are allowed (both supported) and untested. **Message built (2026-12-05, unreleased):** with the agent stopped, `nodecontrol-ctl status` now reads the MOS release file itself and reports `mos_version`, `mos_compatible` and `mos_supported`; the page shows "This MOS version (X) isn't supported by MOS NodeControl Y yet", the supported list, and that identity and pairings are kept. The refusal itself and the hooks are unchanged. Not yet seen on a real server. **2026-12-06:** the Cluster view now also warns before this happens (Versions section, D-033, OL-043): it names a server whose MOS version is not in its own supported list. Not yet seen on real servers. |

## Planned after 1.0

Features the maintainer chose to plan on 2026-12-05. Plans, decisions needed, risks and tests are in [FUTURE-FEATURES.md](FUTURE-FEATURES.md). None is built, and none starts before 1.0 unless the maintainer decides otherwise.

| ID | Feature | Conservative choice now |
|---|---|---|
| OL-041 | F-01 Alerts when nobody is watching: MOS notifications for a paired server going offline or returning, limits on local readings, task outcomes. Needs an exception to D-021 for a light background liveness check, and a rule so only one server sends each cluster notice. | **Built 2026-12-05, brought forward before 1.0** (D-030, `docs/ALERTS.md`): offline and back, four local limits, one sender, test button, activity entries; off by default. Checked locally only (`make test`, `make test-page`). Left: on real servers, **Send test notification** arrives in MOS (OL-025); powering a server off gives exactly one notice and powering it on exactly one more; settings changes are not written to the activity record; task outcomes stay with `notifyTasks`. |
| OL-042 | F-02 Standby copies and "Recover here": scheduled, fenced copies of chosen workloads on a second server; recovery started and confirmed by an administrator when the original is lost (D-024 layer 2). Needs a decision on a permanent boot-time start check so a returning server can't start a recovered workload. Gated on the never-two-copies rule. | Not built. Recovery needs the source server running. |
| OL-043 | F-03 Version and update coordinator: MOS and plugin versions of every server, support warnings before a MOS update (see OL-038), and a guided one-server-at-a-time update with optional evacuation. Remote self-update and any internet release check need their own decisions. | **Phase 1 built 2026-12-06, brought forward before 1.0 (D-033):** the Cluster view has a Versions section (versions of every server, support check against each server's own list, warnings). Left: a look on real servers with one server still on 0.9.14; phases 2 (guided update) and 3 (evacuation, rolling update) are not built. |
| OL-044 | F-04 Cluster activity timeline and audit: tasks and security events (pairing, removal, lock, workload controls, profiles) from every server, merged on any page; adds the pairing audit of OL-031. Decide whether MOS user names may travel to paired servers. | **Built 2026-12-05, brought forward before 1.0** (D-027: no user names). Checked locally only. Left: on real servers, a pairing and a removal appear on all three timelines; registry changes made with `nodecontrold peers …` while the agent is stopped are not recorded; the timeline is not yet in the cluster report. F-01 alerts write to it since 2026-12-05 (D-030). |
| OL-045 | F-05 Saved history and metrics export: chart history on the selected pool so it survives restarts and reaches 7 to 90 days (see OL-036); a Prometheus text file for outside monitoring, with no new port. An HTTP endpoint would need its own decision. | **Built 2026-12-05, brought forward before 1.0** (D-031): 7-day and 90-day rings, saved to the pool, restored at start; a Prometheus text file, off by default. Checked locally only. Left: on real servers, history survives a reboot and shows the gap; whether the 10-minute save keeps disks from spinning down, and which interval to ship; the export file read by a real node_exporter. No HTTP endpoint (needs its own decision). |
| OL-046 | F-06 Storage health across the cluster: SMART results, SnapRAID last sync and scrub, pool-full forecast. First find out on a real server where MOS keeps its SMART and SnapRAID results; choose between reading MOS's results, the kernel, or running `smartctl` in a separate slow collector. Never wake a sleeping disk; never send serial numbers. | Not built. |

## Ideas on hold

Considered on 2026-12-05 and not planned now, by the maintainer's choice. Short records are in [FUTURE-FEATURES.md](FUTURE-FEATURES.md#ideas-on-hold).

| ID | Idea | Status |
|---|---|---|
| OL-047 | F-08 Wake-on-LAN and power actions (wake a peer; clean shutdown or restart after checking for running work). | On hold. |
| OL-048 | F-09 Placement tags and rules for evacuation and move targets. A blocked move must always be reported, never silent. | On hold. |
| OL-049 | F-10 Per-workload usage and destination suggestions. | On hold. |
| OL-050 | F-11 Witness device for a two-server group (D-024 §5). | On hold; matters only if automatic failover is ever built. |
| OL-051 | F-12 Deploy one Compose stack to several servers. | On hold; leans towards orchestration. |

F-07 (self-repairing membership) stays under its existing loops OL-026 and OL-027.

## Closed

| ID | Closed | Outcome |
|---|---|---|
| OL-005 | 2026-11-30 | Plugin id renamed to `nodecontrol` on the maintainer's decision, so MOS's two derived names agree. See DECISIONS D-001. Lab items 6 and 7 still check reinstall and update behaviour on a node. |
| OL-032 | 2026-12-05 | Confirmed on three test servers with 0.9.13: the installer removed the folders left by earlier updates, one version folder remained, and a reboot started the new version with the same node identity and pairings. |
| OL-013 | 2026-12-05 | Both routes worked on MOS 0.6.3-stable test servers: the one-command installer (first install and three updates in place, node identity and pairings kept) and the MOS Hub with this repository added (first install on two servers). Updating through the Hub has not been tried. |
| OL-017 | 2026-12-05 | The actions in `ci.yml` and `release.yml` are pinned to full commit hashes, with the tag kept as a comment (hashes read from GitHub's public API for `checkout` v4, `setup-go` v5, `setup-node` v4, `upload-artifact` v4). Hosted CI passed on the pinned workflow. `release.yml` runs with them at the next release. Updating a pin is a workflow change and needs the maintainer. |
| OL-040 | 2026-12-05 | Every test target now checks the length of the test folder's path first and stops with a clear message naming `NC_TEST_TMP` when it is over 72 bytes (measured: the suite passes at 73 and fails at 78). A shorter folder cannot be chosen automatically without leaving the working tree, which rule 11 forbids. See `docs/TESTING.md`. |

## Release evidence still required

| Area | Next evidence or implementation |
|---|---|
| Foundation | VM install, WebUI query as actual roles, boot ID/fingerprint across restart, uninstall/reinstall and update. |
| Discovery | Reconcile MOS response schemas, verify all three LAN pairs, stale status, Compose attribution, revocation, MOS user permissions and enforceable identity storage. |
| Remote lifecycle | Maintainer deferred local MOS write authority until discovery passes. Validate typed requests, task recovery and audit against every permitted adapter. |
| Migration | Compare the implemented archive and staged import with native backups. Exercise hooks, Compose permission mounts, crashes, cold boots and ownership on real nodes. |
| Evacuation | Run sequential evacuation, revalidation, interruption, report and optional MOS notification on the three guests. |
| Hardening and release | Privilege separation, upgrade and OS-update survival, recovery of lost identities, three-node acceptance, verification of the bundled dependency notices, hosted CI, Hub install and publication approval. |
| OL-039 | 2026-12-05 | Steal time is now reported on its own (`cpu_steal`, current value, omitted when zero) and shown on the Node view when above zero. "Busy" still includes it, so charts, limits and older servers keep their meaning (D-025). Tested against a fixture `/proc/stat`; not yet seen on a virtual machine with a contended host. |
