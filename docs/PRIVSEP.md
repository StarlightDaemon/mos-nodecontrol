# Privilege separation

How MOS NodeControl keeps the code that talks to the network away from root. Decision record: D-026 in [../DECISIONS.md](../DECISIONS.md). Plain-language summary: [SECURITY.md](SECURITY.md).

**Status:** built and tested on the development machine. Not yet run on a MOS server.

## Why

Until 0.9.14 one root process did everything: it listened on TCP 9443, read multicast packets, parsed pairing messages from hosts that are not paired yet, and also started and stopped workloads and imported archives. A mistake in the code that reads the network would have been a root compromise of a NAS.

## The two processes

Both are the same `nodecontrold` binary.

| | Main process | Network process |
|---|---|---|
| Shown by `ps` as | `nodecontrold` | `nodecontrold network` |
| Runs as | root (as MOS starts it) | a fixed unprivileged numeric user and group, no supplementary groups, `no_new_privs` set |
| Started by | the `mos_start` hook, as before | the main process, as soon as its local socket is open |
| Talks to the LAN | never | always: the peer listener (TCP 9443), the multicast socket, every outgoing connection to another server |
| Does | settings, node identity and private key, state files, logs, measurements, task store, workload start and stop, moves, quarantine, archive import, the local administration socket | TLS, HTTP and JSON from the network; discovery; the pairing exchange; introductions; serving `/v1/node` and `/v1/metrics`; fetching other servers' figures; relaying `/v1/control/…` in both directions |
| Can read the private key | yes | no |
| Can write state files | yes | no |

The network process holds no state of its own on disk. It works from a small private folder in RAM (`/run/mos-nodecontrol-net`, next to the main process's run folder), where the main process places read-only copies of the public facts it needs: the public identity record, the peer registry, the cluster address, the pairing lock marker and the waiting pairing requests. That folder never holds the private key.

## How they talk

The main process creates two Unix socket pairs before it starts the network process, and passes one end of each. There is no socket file: nothing else on the server can connect. Each request travels on its own connection, handed across as a file descriptor, and is ordinary HTTP with JSON, so both sides use the standard library's parsers and limits.

- **Helper channel** (network process asks, main process answers): the closed list below.
- **Network channel** (main process asks, network process answers): what the local administration socket and the task worker need from the network side: the cluster and pairing views, the pairing actions an administrator chose, "reload", and relayed requests to one enrolled server.

## The helper: a closed list

The main process treats every helper request as if an attacker had written it. Unknown routes, wrong methods, oversized bodies and malformed JSON are refused. Requests that change state run one at a time.

| Request | Arguments | What the main process checks and does |
|---|---|---|
| `GET /identity` | none | Returns the node ID, public key and fingerprint. |
| `GET /facts` | none | Returns the host name, node ID, status word, plugin version and MOS version: what this server already tells others about itself. Since 2026-12-05 also one yes/no: whether this server sends offline notices (`alerts`), which the network process repeats in its `/v1/ping` answer. |
| `POST /sign/certificate` | none | Builds the 24-hour TLS certificate itself (subject = node ID) and returns it. The caller cannot choose its contents or lifetime. |
| `POST /sign/handshake` | the bytes a TLS 1.3 handshake asks to be signed | Signs only input of exactly that shape: 64 spaces, the text `TLS 1.3, server CertificateVerify` or `TLS 1.3, client CertificateVerify`, a zero byte and a 32- or 48-byte hash. |
| `POST /sign/message` | one discovery or pairing message, at most 8 KiB | Signs only one JSON object whose `proto` is the discovery or the pairing protocol label and whose keys are exactly the ones this build writes for that protocol, each once, with values of the right type (since 2026-12-06; before, only `proto` was checked). No such key matches what the enrollment-invitation reader needs (`Protocol`, `Public`, `Recipient`), so no signable body reads as an invitation; a test proves it, including an invitation with a pairing marker added. The bytes are signed as sent, so 0.9.14 peers verify them as before. |
| `GET /node` | none | Returns the same reviewed answer `/v1/node` always gave. |
| `GET /metrics` | resolution, cursor, run ID, two flags | Returns this server's metrics answer; arguments are bounded numbers and fixed words. |
| `POST /registry/add` | one peer: node ID, fingerprint, endpoint, introducer, time | Validates every field as the registry reader does, applies the peer limit, and **refuses while pairing is locked**. Writes the registry itself. |
| `POST /registry/remove-introduced` | fingerprint, node ID, introducer | Removes a peer only if it was added by that introducer (taking back a refused introduction). |
| `PUT /state/pairing` | the waiting-requests file, at most 1 MiB of JSON | Stores it, so requests survive a restart. It is data for the network process only; the main process never acts on it. |
| `POST /registry/endpoint` | fingerprint, node ID, one private `address:port` | Records a new address for a server that is already enrolled with that key and node ID. Adds nothing and changes no key; limited in rate; writes the activity entry itself. Answers only after the network process's copy of the registry has been refreshed, also when the address was already saved by an earlier attempt whose refresh failed (since 2026-12-06). Not stopped by the pairing lock (D-028). |
| `PUT /state/address` | one private `address:port` | Saves the cluster address after checking it is a private LAN address. Once the server is paired, only when the saved address is gone from this server's interfaces and the new one is present (the root process lists the interfaces itself). |
| `GET /activity` | an epoch and a sequence number | Returns this server's activity entries after that point, at most 500. |
| `POST /audit` | a kind, an actor word, a fingerprint and a few fixed words | Records one activity entry, only of the kinds that happen inside the network process (pairing requested, approved, declined, cancelled; introduction refused), at a limited rate. Server added or removed, the lock, controls, profiles and tasks cannot be reported this way. |
| `POST /notify` | title and message, bounded printable text | Passes a pairing notice to MOS's notification socket, best effort. |
| `…/control/…` | the node ID of the enrolled caller, plus the existing typed request | Checks the caller against the main process's own registry, then handles it exactly as the single process did. Nothing new can be asked this way: the same locks, profiles, fences and refusals apply. |

There is no verb that takes a path, a command line, a file name or a workload operation outside the existing typed routes, and none that unlocks pairing, enables workload controls, installs a move profile or touches an authority record.

## What a takeover of the network process gives an attacker

Assume the worst: a bug lets someone on the LAN run code inside the network process.

- **Not root.** They are an unprivileged user with no groups, cannot gain privileges through set-user-ID programs, cannot read the private key, the state folder, the pools or MOS's files, and cannot start or stop a workload.
- **They can use the node's identity while they hold the process**, by asking the helper to sign handshakes and discovery or pairing messages. They cannot take the key away, mint a long-lived certificate, or sign an enrollment invitation. Restarting the agent ends it.
- **They can ask the main process what a paired server could ask**, naming any enrolled server as the caller. Workload controls stay locked until the administrator enables them, every move still needs a locally installed profile, and no fence, authority epoch, start gate or refusal is reachable except through the existing checks. **But those checks trust the caller's word that it fenced its copy.** While workload controls are enabled on this server and it has a move profile for a workload naming a paired server, a taken-over network process can hand the main process a move of that workload "from" that server (an archive of its choosing, within the profile's limits) and have it started here, while the other server never stopped its copy: the workload would run on two servers. It works the same way for taking a workload back after a move. Shown by `TestForgedInboundMoveFromRelay` and `TestForgedReturnMoveFromRelay` in `agent/internal/control/relay_trust_test.go` (skipped by default; `NC_SHOW_OL052=1` runs them). The same takeover was root in 0.9.14, so nothing got worse, but the never-two-copies rule rests on the network process here. **Lock workload controls when no move is running**; see OL-052.
- **They can answer in a paired server's name.** The main process sends its requests to other servers through the network process and reads the answers from it, so a network process that has been taken over can make up what another server said: its inventory, its figures, and its answers during a move. This server's own records (its authority record, fences, start gate and installed profiles) cannot be changed that way. On the sending side of a move, false answers cannot make this server start the workload again: it is fenced before anything is sent and stays fenced (`TestLyingRelayCannotMakeSourceStartable`). What they can do is make a move look finished when the destination never received or started anything, and then answer "running" when the administrator chooses **Remove retained source data**: the retained copy is then deleted, and if the destination never received the archive, the workload's data is gone. **Before removing retained data, check the workload on the destination from another machine, as the operator guide says**; that check is the only one a taken-over network process cannot fake. Before this change the same takeover gave root, so nothing got worse; closing the gap needs answers signed by the other server's main process, which older versions cannot produce. It is listed as OL-052.
- **They can add a server to the registry while pairing is unlocked**, as a paired server already can through an introduction. **With pairing locked they cannot:** the lock is kept and enforced by the main process. Lock pairing when your cluster is complete. The optional automatic lock ([PAIRING.md](PAIRING.md)) is decided and carried out by the main process alone: its setting is not copied to the network process, and no helper request reads or changes it. The network process can still move the time by really adding a server while pairing is unlocked, which it could do anyway; it cannot put the lock off with a made-up "added" time in the future, because such a time is not counted.
- **They can fake or hide whether a paired server answers.** The once-a-minute liveness check of the notifications feature (D-030, off by default) runs in the network process on request of the main process. A false "offline" or "back" notice, or a missing one, is possible; nothing else follows from an alert.
- **They can read what paired servers may see** (the `/v1/node` and `/v1/metrics` answers) and disturb discovery and pairing.

## The user

A fixed numeric user and group, **60931**, with no entry in `/etc/passwd`. MOS's root filesystem is rebuilt in RAM at every boot and the package is reinstalled each time, so an account created by the package would be re-created at each boot and its number could change; a number needs nothing outside the package and is the same on every boot. The network process owns nothing on a pool or the boot disk, so there is no saved ownership to keep in step. `nobody` was not used: other software runs as `nobody`, and processes of one user can signal and inspect each other.

If another account on the server already uses that number, set `"privsepUser": <number>` in the plugin's `settings.json` to another unused number between 1 and 4294967294. The agent warns in its status when the number belongs to a named account.

## The private key

It stays in the main process and its file is not moved, copied or loosened (OL-002). The network process signs through the helper. The alternative, handing the loaded key to the network process at start, would be simpler and save one local round trip per TLS handshake, but a takeover would then yield the key itself, and with it the node's identity for good. Signing through the helper costs one local request per handshake; connections between servers are few.

## Updating from 0.9.14

Nothing on disk changes. State files keep their owner (root), their mode and their format, so there is no ownership migration to go wrong and an older version can still read them. The node ID, key and pairings are untouched.

## Failure behaviour

- **The network process dies:** the main process logs it, shows it in the local status (`network_process`), and starts it again after 1 second, doubling up to 60 seconds, returning to 1 second after a minute of healthy running. Workloads, tasks and the local page keep working; other servers see this one as offline meanwhile.
- **The main process dies or is stopped:** the network process notices the closed channel and exits. On an orderly stop the main process also ends it.
- **Start-up:** `mos_start` returns at once as before; nothing waits for the network or a pool. The network process starts with the agent, also before the node has an identity (for example while the first pool is not chosen yet), because the local page reads its charts through it. It opens nothing on the LAN until the node has an identity and a cluster address, as before.
- **While the network process is away** the cluster, pairing and chart views on the local page answer "The network part of the agent is restarting. Try again in a moment." and work again by themselves. Status, workloads, tasks and settings are answered by the main process and are not affected.

## The switch

`"privsep": false` in the plugin's `settings.json` runs everything in the one root process, as 0.9.14 did. It exists so a MOS-specific problem found in the lab can be worked around without waiting for a release. It is for diagnosis only; the status shows `network_process: "off (single process)"` and a warning.

When the agent is not started as root (development machines and the test suite), there is no user to switch to. It still runs as two processes with `no_new_privs`, so the split itself is exercised; the status says the user was not changed.

`nodecontrol-ctl status` shows the state as `network_process`: `running as user 60931`, `restarting`, `off (single process)`, or `running (user not changed: the agent was not started as root)`.

## Cost

Measured on the development machine (x86-64, 2026-12-05), agent idle with the LAN switched off, 120 seconds after a 20-second settle:

| | Processes | Resident memory | CPU time in 120 s |
|---|---|---|---|
| `"privsep": false` | 1 | 13.0 MB | below 0.01 s |
| default | 2 | 13.5 MB + 13.4 MB | below 0.01 s each |

So the split costs about 14 MB of memory and no measurable idle CPU: neither process polls the other. The network process asks the main process only when something happens (a handshake, an announcement, a page request), and the main process asks the network process only when the local page or a task needs the LAN. Not measured here: the cost with discovery running on a real LAN, and on a NAS-class processor (OL-029).

## What is tested

Locally (see [TESTING.md](TESTING.md)): the helper's refusals (unknown routes, wrong shapes, oversized bodies, path-like names, signing anything but the three allowed shapes, adding a peer while locked, control from a caller that is not enrolled); two agents paired with the code flow and exchanging inventory, metrics and a control request with the split in place, with the main half failing the test if it ever listens, dials or opens discovery; the real binary running as two processes with `no_new_privs`, an environment of two variables and no descriptor to any file; what the launch would do as root (user, group, empty group list); killing either process; a state directory used by a single-process agent starting unchanged, byte for byte, and going back; the switch. The existing shell tests also drive the real binary, so they now run it as two processes.

Not testable without root or a MOS server: the real change of user, the network process's view of MOS's real filesystem, and MOS's boot with two processes. These are lab steps.
