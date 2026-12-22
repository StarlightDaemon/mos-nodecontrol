# Privilege separation

How MOS NodeControl keeps the code that talks to the network away from root. Decision record: D-026 in [../DECISIONS.md](../DECISIONS.md). Plain-language summary: [SECURITY.md](SECURITY.md).

**Status:** built and tested on the development machine. Not yet run on a MOS server.

The main process owns the ten-minute enrollment deadline. It checks the current window when adding peers and signing enrollment or discovery messages, independently of the copy in the network process. While locked, the only pairing message it can sign is an approval for a peer already in the registry. TLS handshakes remain available. See [pairing lock](PAIRING.md#pairing-lock).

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

The network process works from a private folder in RAM (`/run/mos-nodecontrol-net`, next to the main process's run folder). The main process provides peer identities and endpoints, the cluster address, the pairing window and pending requests. Pending requests contain sensitive comparison inputs. The main process keeps the private key, permission decisions, review records, first-key history and used invitation list outside that folder. It never trusts the worker copy as the source for an authorization decision.

**Confined to that folder (OL-063, D-053).** Where the kernel has Landlock (a Linux security module any process may use on itself, without privileges), the network process confines itself before it starts again with `no_new_privs`: it may then write only in its own folder, and read only that folder, `/proc`, `/sys`, `/etc`, `/usr`, `/dev/null`, `/dev/urandom` and its own binary. The pools, the container folders, the boot device, `/var` and the rest of `/run` are out of its reach, for reading and for writing, even where their mode would let any user in (MOS's `lxc` folder is world-writable). Landlock as used here covers files and folders only: connecting to a Unix socket by its name, to an abstract socket or to a loopback port is not restricted by it, and ordinary permissions decide those as for any unprivileged user. The restriction is made on the thread that starts the program again, so the restarted program, every thread it makes and anything it could start carry it, and nothing can lift it. The health report shows the outcome as `network_confinement`: `landlock ABI <n>`, or `none: kernel has no Landlock` or `none: Landlock could not be applied`, in which case the network process runs as before (an unprivileged user with `no_new_privs`) and the agent log has the same line. Whether MOS's kernel has Landlock is not known yet; the health report on a MOS server answers it.

## How they talk

The main process creates two Unix socket pairs before it starts the network process, and passes one end of each. There is no socket file: nothing else on the server can connect. Each request travels on its own connection, handed across as a file descriptor, and is ordinary HTTP with JSON, so both sides use the standard library's parsers and limits.

- **Helper channel** (network process asks, main process answers): the closed list below.
- **Network channel** (main process asks, network process answers): what the local administration socket and the task worker need from the network side: the cluster and pairing views, the pairing actions an administrator chose, "reload", relayed requests to one enrolled server, and since 2026-12-08 `POST /wake` with one MAC address, which makes the network process send one Wake-on-LAN packet from an ordinary UDP socket to its cluster interface's broadcast address (D-071; no new right).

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
| `POST /registry/add` | one peer and the exact local window deadline | Checks identity, address, peer limit and the original window under the registry lock. Introductions also require opt-in, a current introducer and a new identity or an existing link. |
| `GET /registry/view` | node ID and fingerprint | Returns only whether inventory is allowed for that exact current link. Rejects missing or mismatched links. |
| `POST /registry/finish` | exact window deadline and fingerprint | Closes a matching window after a direct link has been added. It cannot open enrollment or extend the deadline. Administrators who enable introductions retain the original timeout. |
| `POST /registry/remove-introduced` | fingerprint, node ID, introducer | Removes a peer only if it was added by that introducer (taking back a refused introduction). |
| `PUT /state/pairing` | At most 1 MiB of versioned, validated pending requests | Confirms the private file and the worker copy after both writes. A storage failure closes enrollment. A saved request confers no permission. |
| `POST /registry/endpoint` | fingerprint, node ID, one private `address:port` | Records a new address for a server that is already enrolled with that key and node ID. Adds nothing and changes no key; limited in rate; writes the activity entry itself. Answers only after the network process's copy of the registry has been refreshed, also when the address was already saved by an earlier attempt whose refresh failed (since 2026-12-06). Not stopped by the pairing lock (D-028). |
| `PUT /state/address` | one private `address:port` | Saves the cluster address after checking it is a private LAN address. Once the server is paired, only when the saved address is gone from this server's interfaces and the new one is present (the root process lists the interfaces itself). |
| `GET /activity` | an epoch and a sequence number | Returns this server's activity entries after that point, at most 500. |
| `GET /storage` | nothing | Returns this server's storage report (disks, parity, forecast; no serial numbers), read by the main process from MOS's files every 30 minutes (D-063). |
| `POST /audit` | a kind, an actor word, a fingerprint and a few fixed words | Records one activity entry, only of the kinds that happen inside the network process (pairing requested, approved, declined, cancelled; introduction refused), at a limited rate. Server added or removed, the lock, controls, profiles and tasks cannot be reported this way. |
| `POST /notify` | Empty signal | The main process supplies the fixed MOS reminder. Reject any caller-supplied text. |
| `…/control/…` | the node ID of the enrolled caller, plus the existing typed request | Checks the caller against the main process's own registry, then hands it to the control code, which checks the sending server's signature (see "Signed control messages") and then handles it as the single process did. Nothing new can be asked this way: the same locks, profiles, fences and refusals apply. |

There is no verb that takes a path, a command line, a file name or a workload operation outside the existing typed routes, and none that unlocks pairing, enables workload controls, installs a move profile or touches an authority record.

## What a takeover of the network process gives an attacker

Assume the worst: a bug lets someone on the LAN run code inside the network process.

- **Not root.** They are an unprivileged user with no groups, cannot gain privileges through set-user-ID programs, cannot read the private key, the state folder, the pools or MOS's files, and cannot start or stop a workload. Where Landlock confines the process (`network_confinement` in the health report), they also cannot touch any file or folder outside its folder in RAM, including folders that MOS leaves writable for every user, such as the `lxc` folder on a pool (connecting to a socket is not covered by Landlock here; ordinary permissions decide it); without Landlock they can rename a container folder there as any local user can (OL-063).
- **They can use the node's identity while they hold the process**, by asking the helper to sign handshakes and discovery or pairing messages. They cannot take the key away, mint a long-lived certificate, or sign an enrollment invitation. Restarting the agent ends it.
- **They can no longer speak for a paired server in anything that matters for a move.** Control messages between servers are signed by the main processes (next section). A taken-over network process can still hand its main process a request with a paired server's name on it, but without that server's signature the main process takes no workload and no placement from it, and once a server has signed, nothing unsigned in its name at all. Until 0.9.15 the checks trusted the caller's word, and a forged move could have started a workload here that another server still ran. `TestForgedInboundMoveFromRelay` and `TestForgedReturnMoveFromRelay` in `agent/internal/control/relay_trust_test.go` showed that; they now run with every other test and the forgeries fail.
- **They can no longer answer for a paired server during a move.** A move starts only when the destination's main process has signed its first answer; every later answer must be signed too, and so must the answer that guards **Remove retained source data**. A relay that makes answers up is found out at the first one, before anything is fenced (`TestLyingRelayCannotMakeSourceStartable`, `TestRetainedCopyIsNotRemovedOnAnUnsignedAnswer`). They can still make up what is only shown: another server's inventory and figures on the page, and, for a server that has never signed (0.9.15 or older), its answers about its own tasks.
- **They can still stop messages, and send a genuine one again.** Dropping or delaying a message makes a move fail or wait; it cannot make two copies run. A genuine signed message sent again is treated as the retransmission it looks like: a move request is tied to its transaction and authority epoch, a command to its request ID, an answer to the one request it answers.
- **They can add a server to the registry while pairing is unlocked**, as a paired server already can through an introduction. **With pairing locked they cannot:** the lock is kept and enforced by the main process. Lock pairing when your cluster is complete. The optional automatic lock ([PAIRING.md](PAIRING.md)) is decided and carried out by the main process alone: its setting is not copied to the network process, and no helper request reads or changes it. The network process can still move the time by really adding a server while pairing is unlocked, which it could do anyway; it cannot put the lock off with a made-up "added" time in the future, because such a time is not counted.
- **They can observe pending comparisons and request a generic reminder.** The network process handles pending exchanges. Treat the server as compromised if the process is taken over. The helper accepts no notification content from it.
- **They can fake or hide whether a paired server answers.** The once-a-minute liveness check of the notifications feature (D-030, off by default) runs in the network process on request of the main process. A false "offline" or "back" notice, or a missing one, is possible; nothing else follows from an alert.
- **They can read what paired servers may see** (the `/v1/node` and `/v1/metrics` answers) and disturb discovery and pairing.

## Local access decisions

The network process authenticates the peer certificate and asks the helper for the current inventory decision. A missing or invalid decision fails closed even with a stale network mirror. The network process can read local dashboard data for its own work. This check limits the normal HTTP routes and cannot prevent deliberate disclosure by an already compromised network process.

Only an authenticated local administrator may edit permissions. The helper offers no route to write them. The main process checks the actual sender and capability separately for commands, transfers, host maintenance, Compose deployment and terminal requests. Queued peer commands keep the local permission revision privately. Revocation, suspension and re-grant invalidate earlier requests at their next check. Existing MOS calls cannot be recalled.

## Signed control messages

Since 0.9.16 (D-041). TLS between two servers ends in the network processes, so TLS alone no longer tells a main process who wrote a control message. The main processes therefore sign for each other, and the network processes only carry the bytes.

**What is signed.** Every `/v1/control/…` request carries the header `Nodecontrol-Signature`, made by the sending main process with the node's key over: a fixed label, the sender's node ID, the recipient's node ID, the method, the path, a fresh random number, and the SHA-256 of the body. The answering main process signs its answer (`Nodecontrol-Answer-Signature`) over: a second fixed label, both node IDs, the method and path, the request's random number and body hash, the status code, and the SHA-256 of the answer. So an answer fits exactly one request. A streamed archive is not signed as an answer; it is checked, as before, against the digest inside the signed offer that asked for it.

**How it is checked.** The receiving main process accepts the key in the header only when its fingerprint is the one its own registry holds for that node ID. The first time it verifies a signature from a server it writes that server's node ID and key fingerprint to `control-signers.json` in the state folder, before it acts on the message. That file is the main process's alone: it is not copied to the network process and no helper request reads or changes it.

**A node ID keeps its first key.** The registry writer retains each enrolled node ID and its first key fingerprint in the private file `node-keys.json`, up to 1,024 entries. Legacy registries seed this record on their first edit. An existing version 3 registry needs the corresponding record to add a peer or increase permissions. A missing, damaged or inconsistent record does not become an empty history. Pure removals and suspension may still reduce access. The helper never copies that file to the network process or exposes a history query.

An introduction cannot recreate a former link. The main process checks the current introducer, enrollment window and history under the registry lock. A known but absent node ID or key requires direct pairing. This restriction on automatic introductions does not make a compromised network worker safe while enrollment is open. The worker can still request direct enrollment during the administrator's window. Keep pairing closed outside the intended exchange.

**The rules.**

| Situation | What the main process does |
|---|---|
| A request or answer with a signature that does not verify | Refused. There is no falling back to "unsigned". |
| Anything unsigned in the name of a server that has signed before | Refused, request or answer, whatever it asks. Also refused: that node ID under another key. |
| An unsigned request from a server that has never signed (0.9.15 or older): `placement`, `compose-placement`, `prepare`, `commit` | Always refused. These make this server take a placement or a workload. |
| An unsigned request, from any server, for `plan-facts`, `links`, `removal-notice` (D-066), `tags` (D-067), `maintenance-ticket` or `maintenance` (D-069) | Always refused. These are newer than 0.9.15: a server that sends them also signs, so an unsigned one is made up. |
| Other unsigned requests from a server that has never signed | Only a status read with an inventory grant is accepted. Tasks, writes, disconnect requests and move checks require signatures. |
| An unsigned answer from a server that has never signed, to `command` | Accepted for compatibility with older servers. |
| `disconnect-check` and `disconnect` | Require signed requests and answers. The main process issues a one-use ticket bound to the caller and current link. The network worker cannot use it for a different link. |
| `vm-order` (D-128, development only) | Require signed requests and successful answers. Both endpoints resolve the same order privately. The helper carries temporary tickets and task receipts. It cannot supply a disk or approve an order. |
| `vm-ready` and `vm-wire/…` (D-129, development only) | A signed readiness request and reply identify a live worker’s one-use download. Signed GETs carry the inner VM TLS records as streaming responses. Both endpoints bound the bytes and the time. The helper cannot interpret or authorize the transfer. |
| An unsigned answer to anything else (`preflight`, `plan-placement`, `prepare`, `commit`, `verify-activation`, `placement`, `compose-placement`, `placement-proof`) | Refused: "the other server does not sign its control messages; update MOS NodeControl on it first". |
| The record of signers cannot be read | Refused. It is never read as "nobody has signed". |

**Between versions.** Finish every move before upgrading. Older hosts may still share inventory or accept commands more broadly. Upgrade both ends and grant the required permissions before starting a move. An interrupted move can remain fenced until compatible peers and permissions are restored. Never downgrade or replace registry files to bypass a refusal.

**A refusal is recorded.** The Activity view of the refusing server shows "Refused a control message in the name of …" with the reason, at most once an hour for each server and reason. The main process writes it; the network process cannot.

**An accepted unsigned message is recorded too.** When the main process takes an unsigned request or answer from a server that has never signed, the Activity view shows "Took an unsigned control message from …", at most once a day for each server. Between two updated servers that entry should never appear after their first control message; if it does for a server that is up to date, something between the two main processes is removing signatures.

**The helper's list is unchanged.** No request was added. What is signed here starts with a fixed text label; the helper signs only a TLS 1.3 handshake input (which starts with 64 spaces) and one discovery or pairing JSON object, so the network process cannot obtain a control signature from it. Tests hold both.

**What it does not do.** It does not hide control messages from the network process, which still carries them (and the archive of a move). It does not stop a taken-over network process from dropping messages. And it does not help when the registry itself was wrong: while pairing is unlocked, a taken-over network process can add a server of its own, as before (under a node ID this server has not seen; never under a known one). It can also remove a link that came from an introduction, or pass on a made-up "remove link" in the name of a server that has never signed; both only take a link away, and the server cannot be put back under another key. Lock pairing when the cluster is complete.

**Known limits.** (1) A server learns that another one signs at their first control message. Until then a taken-over network process can keep stripping signatures and that server stays "never signed": the requests that were open in 0.9.15 stay open in its name, never a move, a placement or an answer during a move. The Activity entry above is how that shows. (2) The two records only grow and have fixed sizes (256 signers, 1,024 node IDs); when one is full, new servers are refused until the maintainer's documented clean-up, which does not exist yet. (3) A command is protected against being sent twice by its request ID in the task history, which is on the data pool; if that history is lost, an old signed start or stop for this server's own workload could be taken again. It cannot start a workload this server does not own. (4) A signed message that was held back can be delivered late: a stop or start for a workload the server still owns, or a "remove link" after the two were paired again.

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

Locally (see [TESTING.md](TESTING.md)): the helper's refusals (unknown routes, wrong shapes, oversized bodies, path-like names, signing anything but the three allowed shapes, adding a peer while locked, control from a caller that is not enrolled; no signature on a control message, no access to the record of signers, no refusal entry from the network process); signed control messages (`agent/internal/control/signed_test.go`, `relay_trust_test.go`: forged moves and placements, changed and redirected requests, changed and replayed answers, the rule for servers that do not sign, the tie between a node ID and its key); two agents paired with the code flow and exchanging inventory, metrics and a control request with the split in place, with the main half failing the test if it ever listens, dials or opens discovery; the real binary running as two processes with `no_new_privs`, an environment of two variables and no descriptor to any file, reporting its confinement (`agent/cmd/nodecontrold/confine_split_test.go`); a process confined the same way writing in its own folder and refused outside it (`agent/internal/privsep/landlock_test.go`, skipped on a kernel without Landlock); what the launch would do as root (user, group, empty group list); killing either process; a state directory used by a single-process agent starting unchanged, byte for byte, and going back; the switch. The existing shell tests also drive the real binary, so they now run it as two processes.

Not testable without root or a MOS server: the real change of user, the network process's view of MOS's real filesystem, and MOS's boot with two processes. These are lab steps.
