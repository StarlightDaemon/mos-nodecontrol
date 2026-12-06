# Testing

Two kinds of evidence exist here, and they are kept apart: what runs on the development machine, and what only a real MOS node can show.

## Local tests (no MOS needed)

`make test` runs all of these. Nothing in them binds a network port, starts a service or leaves a process behind. Temporary files go in short directories under `NC_TEST_TMP` (default `.tmp` in the working tree).

**Long working-tree paths.** Tests create Unix sockets below `NC_TEST_TMP`, and a socket path is limited to about 108 bytes. Every test target first checks the folder's path (`make check-test-tmp`): above 72 bytes it stops at once and says so, instead of failing somewhere in the middle. In that case choose a shorter folder that you own, for example `make test NC_TEST_TMP=/path/to/short/folder`. Keep it off the system temp directory (rule 11) and remove it afterwards. GitHub's runners have a short path and need nothing.

| Check | Where | Covers |
|---|---|---|
| gofmt, `go vet` | `make lint-go` | Formatting and static checks. |
| shellcheck | `make lint-shell` | `functions`, packaging scripts and the shell tests. |
| Metadata | `tests/pluginconfig_test.sh` | `VERSION` is plain `X.Y.Z`; `plugin.config.js` parsed with MOS's own regular expressions gives the right name, version and display name and the same version as `VERSION`; Hub JSON is valid and consistent with the plugin. |
| Hygiene | `tests/hygiene.sh` | No private IP addresses, lab host names, internal DNS suffixes, key material or tokens in any file that would be committed. |
| Go unit tests | `agent/internal/...` | Config precedence and refusals; MOS release parsing and mount detection; identity creation, reload, corruption and permissions; health report and Unix-socket server; log rotation and reopen; the run loop (lock, restart keeps identity, waiting for a pool, no regeneration of a corrupt identity). |
| Hook harness | `tests/functions_test.sh` | Sourcing `functions` has no side effects; version detection with and without `jq`; every hook refuses on an unsupported MOS; `mos_start` run the way the boot script runs it, with a pipe to a reader that only ends when all holders close it: returns in milliseconds, the agent keeps running, its descriptors 0 to 2 are `/dev/null`, it holds no end of the pipe; a second `mos_start` is a no-op; `plugin_update` restarts and keeps the identity; `uninstall` stops the agent and keeps the identity; the identity survives a simulated reboot. |
| Discovery and pairing | `agent/internal/federation`, `agent/internal/control`, `agent/internal/agent` | Three agents on an in-memory LAN (no sockets): automatic address choice from fixtures; announcements, queries, cache limits, forged and conflicting announcements; the scan; pairing with a code, approval, decline, cancel, expiry, restart in the middle, an attacker in the middle, replays and limits; introductions on, off and retried; unenrolled certificates refused on every non-pairing route. `make test` sets `NODECONTROL_LAN=off`, so agents started by tests never open the LAN listener or the multicast socket. |
| Metrics sampler | `agent/internal/metrics` | A fake `/proc` and `/sys` tree: CPU, memory and swap figures; no swap; 256 cores; AMD, Intel, zenpower, thermal-zone and no sensor; network rates and which interfaces count; hardware facts; pools by name only; ring wrap-around and cursors; one-minute averages; no paths, addresses or interface names in any output; zero allocations per sample; the sampler stops with the agent. `BenchmarkSample` and `TestSoak` (`NC_SOAK=10m`) measure cost. |
| Cluster metrics | `agent/internal/federation`, `agent/internal/agent`, `agent/cmd/nodecontrol-ctl` | Four agents on the in-memory LAN: every node's figures from any node; only new points after a cursor; a silent peer shown stale with last seen and not re-dialled at once; a restarted peer's history replaced; an older peer (404) falling back to `/v1/node`, then upgraded; a removed peer dropped; `403` for an unenrolled certificate; a scan for forbidden fields; oversized and hostile answers from a fake peer; the local socket routes with the LAN off; the CLI's argument checks. |
| Notifications | `make test` (`agent/internal/alerts`, `federation/ping_test.go`, `control/alerts_test.go`, `agent/split_alerts_test.go`), `make test-page` (`page/tests/alerts.mjs`) | Off by default and no check runs then; offline after 3 misses and back after 2 answers; a flapping server; exactly one notice with 3, 4 and 5 servers; takeover when the sender is gone; the sender choices; a never-seen and a removed server; each limit with its window; the hourly cool-down; the settings file (missing, damaged, out of range, saved through a temporary file); the test notification and its activity entry; `/v1/ping` for enrolled keys only, the fallback for an older server, and the measured cost of one round; settings saved and tested only through the administrator channel; with two processes, a server that stops answering produces one notice and one activity entry; the page section (everything off, form to settings, a bad limit refused with the field named, the agent's refusal shown, active alerts, the wording of alert entries). Not covered: MOS actually showing the notification. |
| Longer pairing code | `make test` (`federation/longcode_test.go`, `config/longcode_test.go`, `agent/split_longcode_test.go`), `make test-page` (`page/tests/longcode.mjs`) | Both lengths; the setting on the asking side, the approving side, both and neither; the code and its length survive a restart; a request from a server without the field to a long-code server is refused and to a plain server works; a long-code server asking an older server, or offered 6, 7 or 1000 digits, stops before revealing its number, with a message naming the server to update; the length removed or lowered on the way breaks the signature; Pair all with mixed settings; the activity note; with two processes the setting reaches the network process; the page says "10-digit code" on both lists and leaves short codes as they were. The earlier short-code tests are unchanged. |
| Address changes | `make test` (`federation/endpoint_test.go`, `privsep/endpoint_test.go`, `agent/split_address_test.go`) | A moved server tells its paired servers and they follow; nothing changes unless the pinned key answers at the new address (nobody there, another server there, another subnet, a public address, a host name, unknown fields, an unpaired caller); pacing; a locked server still follows; an announcement from a new address is followed, a replayed old one and one signed by another key are not; an older server (404) counts as told, an offline one is retried; the registry entry keeps everything but the address; with two processes the root process re-checks both the registry change and the server's own new address, and two split agents follow a change end to end. |
| Activity record | `make test` (`agent/internal/audit`, `tasks/audit_test.go`, `federation/activity_test.go`, `privsep/activity_test.go`, `agent/split_activity_test.go`), `make test-page` (`page/tests/activity.mjs`) | Every security action writes an entry; the closed vocabulary drops anything else; limits and pruning; cursor and epoch; the answer from another server is cleaned and scanned for forbidden fields; an older server (404) and a silent one are marked, not hidden; with two processes the network process can report only pairing kinds, at a limited rate; the page merges by time, labels each entry with its server, says which servers are missing, and asks only while the view is open. |
| Page views | `make test-page` (`page/tests/metrics.mjs`, `views.mjs`, `widget.mjs`) | History merging, formatting and the poller (one request in flight, pause when hidden, back-off after three failures) with fake timers; the Cluster and Node views and the chart rendered from fixtures, including offline, older-version and single-server states and the chart tooltip; view switching and remembered choices; Manage unchanged (`dashboard.mjs`, `pairing.mjs`); the Dashboard card's rows, "+N more", not-set-up and error states, and that it stops asking when removed. |
| Package | `make test-package` | The `.deb`'s name, control fields and contents; nothing outside the expected paths; the packaged binaries run and report the version; the `.md5` verifies; the side-load tarball has the plugin-folder layout the boot script expects (version folder named plain `X.Y.Z`, one `.deb`, `functions`, `template.json`). |
| Race detector | `make test-race` | Go tests under `-race` (needs cgo). |

CI (`.github/workflows/ci.yml`) runs `make test`, builds the package and runs `make test-package` on a GitHub-hosted Ubuntu runner. `release.yml` builds and publishes a release when a plain `X.Y.Z` tag is pushed; it has run for every public release since 0.9.6 and is never run without the maintainer's approval. Both workflows use actions pinned to full commit hashes (the tag is kept as a comment).

**Privilege separation** (`docs/PRIVSEP.md`) is tested at three levels, all in `make test` and `make test-race`: the helper alone (`agent/internal/privsep`: every refusal, the three signable shapes, the registry guard and the pairing lock, the control caller check); two agents each in two halves on an in-memory LAN (`agent/internal/agent/split_test.go`: pairing with the code, inventory, metrics and a control request across both halves, the lock, a restart of the network half, an unchanged state directory); and the real second process (`agent/cmd/nodecontrold/split_test.go`: the test binary starts itself as the agent, which starts `/proc/self/exe network`; the test reads `/proc` to check `NoNewPrivs`, the environment and the open descriptors, then kills each process in turn). These run without root, so the user is not changed in them.

### What local tests do not show

- The real change of user for the network process (it needs root), its view of MOS's filesystem as that user, and MOS's boot and stop with two processes (OL-029).

- Anything that happens inside MOS: that MOS accepts the `.deb`, runs the hooks as expected, runs `nodecontrol-ctl` through its query API, or loads the page.
- The page in a browser. It compiles and is packaged; it has not been rendered.
- The cluster dashboard on MOS: whether MOS's Dashboard shows the card, the page inside the real WebUI in both themes, real sensors, pools and network interfaces, and the sampler's cost on NAS hardware. The views were rendered locally in headless Firefox with a simulated host and fixture data only.
- Real multicast. The UDP socket code (`multicast.go`) is not run locally; whether announcements cross a given switch or virtual bridge is only shown on real servers. The scan is the fallback.
- MOS's notification socket for pairing requests, and whether anything on MOS filters port 9443.
- The boot disk's behaviour: its filesystem type, whether mode 0600 holds there, and what happens to `/boot/optional/mos-nodecontrol` on uninstall and reinstall.
- Real boot ordering: pools mounted, network up or down.
- An `arm64` package. `make build ARCH=arm64` compiles; nothing more is claimed.

## Lab checklist for 0.0.1

To be run on a disposable MOS 0.6.3-stable development node, never on a node holding data that matters. Items 1 to 5 are the acceptance tests the maintainer listed; the rest come from the open loops. Record each result (pass, fail, notes) in `docs/DEVELOPMENT.md` with the date.

Preconditions: a node running 0.6.3-stable with a pool mounted; a way to reboot it; the built `dist/` files (or a published release).

**Acceptance**

1. **Installs through MOS.** The plugin installs and appears in the plugin list. `/boot/optional/plugins/nodecontrol/` holds `template.json`, `settings.json` and one `X.Y.Z/` folder with the `.deb`, `.md5`, `functions` and `plugin.config.js`. The agent is running.
2. **Status is healthy.** `nodecontrol-ctl status` (run directly, and through the MOS query API) reports `"status":"ok"`, a node id, the plugin version and MOS version `0.6.3-stable`.
3. **The page shows status.** The plugin page shows the same node id, version, uptime and health, refreshes, and shows "Agent not running" when the agent is stopped.
4. **Reboot.** After a reboot the agent is back without anyone starting it, the node id and key fingerprint are unchanged, and MOS's boot is not delayed (compare boot time with and without the plugin; check the boot log for the plugin's start line and "Start script finished successful").
5. **Uninstall.** After uninstalling through MOS, the agent is stopped and the identity files are still in the state directory.

**From the open loops**

6. **Reinstall keeps the identity.** Install again after uninstalling: same node id. (OL-002)
7. **Update path.** Install `X.Y.Z`, then a later release: exactly one version folder remains, the agent restarts, the node id is unchanged. (D-001)
8. **State directory.** Which filesystem backs `/boot`? Does the key file keep mode 0600? Does the health output show a permissions warning? (OL-002)
9. **Version gate.** On a node reporting another MOS version (or with the release file temporarily unreadable), the install completes but the agent does not start and the log shows why. (OL-004)
10. **Detach.** `ps` shows the agent with no controlling pipe to `logger` after boot; the boot log has no "timed out" line. (D-007)
11. **Query API as MOS runs it.** `nodecontrol-ctl status` works when run by MOS's query API (which user does it run as; can it reach a mode 0600 socket?). (OL-006)
12. **Pool not mounted at start.** Configure a log pool, stop the pool or boot without it: the agent starts, reports `degraded`, writes nothing under the pool's mount path, and recovers when the pool mounts. (OL-002)
13. **Side-load.** Extract `dist/mos-nodecontrol-<X.Y.Z>-release.tar.gz` into `/boot/optional/plugins/`, reboot: the agent starts. (OL-001)
14. **MOS OS update.** After a MOS update, the plugin and its identity are intact and `mos_osupdate` reported the version. (OL-011)

## Development branch evidence, 2026-12-01

The foundation build passed make test, package creation and package inspection on the development machine. A frozen copy is reserved for the VM installation round.

The development build passed make test, make test-race, make package and make test-package locally. Three test nodes exchanged authenticated HTTPS responses over Unix sockets. A wrong pin, expired or replayed invitation, invalid signature and revoked identity were rejected. A failed peer read retained the previous observation. Synthetic MOS responses verified the workload projection and missing-schema behavior. A local filesystem fixture verified task idempotency, restart recovery, cancellation, audit ordering and refusal of an absent pool. The page compiled. MOS acceptance, actual LAN networking and hosted CI remain pending.

Additional local checks cover a 62-state model of the proposed authority protocol across restarts, starts, lost grants and acknowledgements. This model assumes effective quarantine on each normal start path. MOS must substantiate that assumption in L20–L26. Placement checks cover names, MACs, memory, compatible CPU, staging space and sequential reservations. Synthetic transport tests cover interruption, range mismatch, successful resume and corrupt bytes. The rootless GNU tar/zstd fixture checks content, current UID/GID, modes, ACLs, a user xattr, sparse allocation, hard links and symlinks. Native MOS backup fidelity and privileged capabilities remain open.

Run make test-page after installing the locked page dependencies. It mounts the compiled Vue page in a test renderer, supplies a mock MOS query host, and checks local and stale peer data, workloads, tasks and the stopped state. Run make test-artifact on a filesystem supporting POSIX ACLs and user xattrs, with GNU tar, zstd and the ACL utilities.

A separate authority ledger test uses two on-disk stores and a fake runtime helper. It reconstructs both ledgers after a lost grant, replays delivery, rejects wrong senders and altered digests, transfers ownership back at a higher epoch, and rejects stale messages. A race test competes two moves for one source. These checks cover durable protocol decisions. The MOS WebUI, MOS API, CLI and boot paths still require live attempts on disposable VMs.

## Rough-test implementation

Run make test, make test-race, make test-artifact, make package, make test-package and make test-page. The new two-node integration submits a migration from one peer to another, transfers verified bytes over pinned TLS on Unix sockets, injects an activation failure and inspects the source journal. A fresh request reconciles the relinquished transaction and finishes activation. A separate two-peer test executes an LXC start against a Unix-socket MOS simulator, verifies the running state, records an unmanaged guest during evacuation, and rejects a restart in maintenance. The native adapter tests exercise real zstd, tar, directory exchanges and persisted receipts with synthetic LXC and Docker command responses. They check a bind tree, named volume, link layout and sparse allocation, plus refusal of an archive with a symlink ancestor. The page test signs a real command using a temporary Web Crypto key and verifies the signature.

The MOS acceptance round must establish that its installed runtime follows the upstream contracts. Include named and bind data checks, attempts to start the source via each native and MOS path, a post-grant disconnection, both boot orders, cold autostart, plugin removal and an independent application health observation. Preserve both histories before restoring any snapshots.

## Graphical migration candidate

The 0.9.2 suite tests source size and file-type refusal before shutdown, increased storage limits, durable activation acknowledgement and explicit cleanup of verified retained source data. The Firefox fixture and package comparisons are recorded privately alongside each tested candidate. Goal completion requires equivalent observations on the supported guest operating system.

The migration package includes FuzzLedgerRecovery. Its input is a sequence of actions on two independent disk-backed authority ledgers, including native helper failure, restarts and replay of delayed grants. Each step checks epoch monotonicity and exclusive permission to start. The federation renewal test exercises a cached leaf reaching its renewal window, pin verification for its replacement, expiry and revocation.

Run `make test-operator` for the browser-to-agent integration check. Two independent local fixtures accept encrypted sessions from the actual page module through the built nodecontrol-ctl. The fixture delivers browser window messages, routes mutual TLS over Unix sockets, and simulates MOS authentication, inventory and restart responses. It checks bilateral GUI approval, read-only access before unlock, remote task submission, reply loss, retry after a page reload, and attribution to the initiating administrator. The expected outcome is one MOS restart and one durable task. This target also runs under `make test`. Browser-origin, SSH, package-manager and reboot behavior on MOS still require the guest round.

The offline native adapter tests inject a filesystem writeback failure after extracting each supported workload type. Before retry the destination must have no preparation receipt, visible workload data or running workload. The retry must complete with the expected data. For guest boot acceptance, record the init service's boot result as well as plugin health. The pinned upstream boot script reads a Bash-specific pipeline status after the plugin hook.
