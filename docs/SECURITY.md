# Security overview

How MOS NodeControl is protected, in plain terms. For the full list of threats and tests see [THREAT-MODEL.md](THREAT-MODEL.md); for the exact messages see [PAIRING.md](PAIRING.md).

MOS NodeControl is built for a private home or lab LAN. It is a test build: nothing here has been reviewed by an outside party.

## The short version

Removing a link requires a current local review in the dashboard. Review details stay out of copied reports. Both steps of a reciprocal disconnect require signed requests and answers tied to the current enrollment. A missing task pool or an unreachable peer does not prevent local removal. Check the other server separately and keep any interrupted workload stopped until ownership is clear.

A pending LXC storage choice, direct return, host change or link removal belongs to the MOS login that requested the review. The agent checks that login again after looking up the facts. Signing in again, even as the same account, requires a fresh review. The pending record holds a combined digest in memory. It contains neither a reusable credential nor a separate session identifier. Desktop responses ask browsers and intermediaries to avoid caching the result. An already approved direct return remains a distinct, time-limited permission that a current administrator can cancel.

- Every server has its own key pair, created on first start. The private key never leaves the server.
- Servers only trust each other after an administrator approves the pairing **on the receiving server**.
- After pairing, the two servers recognise each other by key, not by name or address, and everything between them is encrypted (mutual TLS 1.3).
- The plugin sends nothing outside your LAN and accepts nothing from outside it.

## Approving a direct return

Moving a workload through a third server does not automatically authorize that server to send it back. The former owner can compare signed handoff records from the previous destination and the current owner. A local administrator must verify the current owner's fingerprint and confirm the workload. The unused permission can be cancelled and expires within five minutes. It also disappears on agent restart.

Successful preparation adds the current owner as a saved move peer for this workload, including future moves and recovery. Use the link permissions to suspend further remote control. Local storage, networking and ownership checks still apply. If the servers disagree, resolve the records before continuing. Never start a retained copy to recover a missing owner.

## What the six-digit code is

Compare the codes on the two authenticated MOS NodeControl pages. A pairing notification only asks you to open the plugin. Older releases may include a server name and code in MOS notifications. Treat old notifications and forwarded copies as private. Upgrading cannot recall them.

The server keeps pending requests, including the inputs needed to show the codes, in a private owner-only file and a working copy in memory. The network process needs these inputs during pairing. Anyone able to read a state backup can read them too. Restrict access to backups and never attach raw state files to a support report. On expiry, the next cleanup removes the inputs from an unconfirmed approval while retaining the one-sided link warning. Closing pairing does not erase older backups.

When you choose **Pair** or **Pair all**, each pair of servers shows a six-digit code on both pages.

- **It is not a password.** Nobody types it, and it unlocks nothing. Someone who sees or guesses it gains nothing.
- **It is a check that the two servers are really talking to each other.** Both servers compute it from both servers' keys and from two random numbers, one from each side. If something on your network sits between them and swaps in its own key, the two pages show different codes.
- **Nobody can steer it.** Each server fixes its random number before it sees the other's. So an attacker in the middle cannot try values until the codes match; a swapped key gives matching codes by luck once in a million attempts, and every attempt needs you to look at a code and choose **Approve**. Guessing cannot be automated.
- **Each server has its own code.** With **Pair all**, the page lists one code per server. A single shared code would be weaker: an attacker could learn it from one server and replay it to another.
- **It only works if you compare it.** Approving without looking still pairs the servers, but gives up the protection against an attacker who is active on your LAN during those ten minutes.

The lasting protection is the keys. The code only protects the moment two servers first meet.

**A 10-digit code** is available for networks you trust less (since 0.9.15): set `"longPairingCode": true` in the plugin settings of a server and every pairing with it shows ten digits, so a swapped key matches by luck once in ten billion attempts. Both pages say "10-digit code". A server on 0.9.14 or older cannot pair with a server that has this setting; the page says which server to update.

## What someone on your LAN can and cannot do

**Cannot:**
- pair a server without an administrator choosing **Approve** on it;
- read anything or control anything without being paired;
- get trusted by sending a fake announcement (announcements only fill a list);
- reuse an old pairing request or approval;
- reach the service from another network: it listens on one private LAN address only, and discovery packets do not cross a router.

**Can (nuisance, not a break-in):**
- appear in **Servers on this network** under any name. Names are not trusted; the code is;
- send pairing requests that show up for approval (at most 8 waiting, 5 per sender per minute, each gone after 10 minutes), unless pairing is locked on that server;
- slow discovery or pairing down by flooding.

## The layers

| Layer | Protection |
|---|---|
| You → the page | MOS's own login. The page is part of the MOS WebUI. |
| Page → agent | Administrator actions (Pair, Approve, workload controls) travel in a single-use encrypted request that carries your MOS session; the agent checks with MOS that you are an administrator. |
| Agent's local socket | Usable by root only; both ends check who is on the other side. |
| Server ↔ server | Mutual TLS 1.3 with the keys pinned at pairing. Every request re-checks that the peer is still paired, so removing a link cuts it off at once. A server that is not paired can reach only the pairing routes (`/v1/pair/*`); `/v1/node`, `/v1/metrics`, `/v1/control/…` and `/v1/peers/introduce` answer paired servers only. |
| Workload control | Locked on every server until its own administrator enables it. Moves also need a profile approved on the receiving server. The choice is remembered (`workload-controls.json`, root only, no login in it) until Lock; after a restart or a login expiry the controls stay off until an administrator opens the page, which then hands over the session again by itself (D-081). |
| Network | One TCP port and one UDP port (9443) on the cluster address. Discovery packets have a hop limit of 1. |

## What paired servers can see of each other

From 0.9.12 every paired server can read these about every other, over the same encrypted link, to draw the cluster dashboard:

- host name, MOS version, plugin version, the list of MOS versions its plugin supports (checked and cut to 16 short names by the receiver), kernel version, CPU model, number of cores;
- CPU use (total, per core, and the part taken by a virtual machine's host), load, memory and swap use, CPU temperature;
- network throughput as rates (bytes per second), never addresses;
- disk names (such as `sda`), sizes, kinds and models;
- pool names, sizes and free space;
- the workload list, as before, and since 2026-12-08 each workload's CPU and memory use (D-068).

**Not sent in the metrics answer:** IP or MAC addresses, network interface names, folder paths, disk serial numbers, running processes, file names or anything from inside a container or VM.

Only paired servers can ask (`GET /v1/metrics`, enrolled keys only; everyone else gets a refusal), the request cannot change anything, and no new port is opened. A server asks the others only while someone has the page or the MOS Dashboard open. The history behind the charts is kept in memory and never written to disk. A server that receives numbers treats them as untrusted: sizes are capped and text is cleaned before it is shown.

The history behind the charts is saved on each server's own pool since 2026-12-05 (readable by root only) and is never sent anywhere except as chart points to paired servers. An optional file with the server's own readings for outside monitoring is off by default and opens no port; see [CLUSTER-DASHBOARD.md](CLUSTER-DASHBOARD.md).

Since 2026-12-08 (unreleased) paired servers can also read each other's storage health (`GET /v1/storage`, enrolled keys only, read-only): disk names, models, temperatures, sector and error counts and power-on hours, each pool's SnapRAID last sync, scrub and check, and a pool-full forecast. Disk serial numbers are read from MOS's disk-monitor files only to tell the disks apart on the server itself and are never sent. The pool-usage record behind the forecast stays on the server's own pool, readable by root only.

**Cluster terminal (D-074).** Linked servers can run only nine named, read-only commands here (`status`, `versions`, `uptime`, `memory`, `pools`, `disks`, `workloads`, `tasks`, `log`), and only after a MOS administrator here turns it on (`terminal-allowed.json`, root only; off by default). Nothing typed is run: each name maps to code that reads. Requests are signed, at most one a second from each server, answers are plain text of at most 4 KiB, and both servers record each command.

**Compose deploys (D-073).** A linked server can create a Compose project here only after an administrator here turned it on (`deploy-allowed.json`, root only; off by default) and while workload controls are on. The request is signed, carries a request ID that runs once (the last 256 kept in `deploy-requests.json`), a project name and a definition of at most 16 KiB; no `.env` and no other file travels. A name in use as a MOS project, a MOS template or a move record is refused. The project is created through MOS's own Compose API, without automatic updates or boot autostart. Both servers record it, without the definition. A Compose definition can mount host paths or run privileged containers: allowing deploys trusts the administrators of linked servers with that.

**Wake-on-LAN (D-071).** Each server tells its linked servers the MAC address of its cluster interface, only inside the signed answer to a links request (D-066, asked only when an administrator chooses **Ask linked servers**), never in metrics, logs, exports or the Activity view. A server keeps the last one per linked server in `peer-macs.json` (root only). An administrator's **Wake** sends one packet on the cluster network, at most one every 30 seconds per server, only for a linked server offline for a minute.

The rolling update checklist (D-070) adds no request of its own: it is kept in the browser, and its update step is the remote maintenance action below.

**Remote maintenance (D-069).** A linked server can ask this server to update MOS NodeControl, restart or shut down, only for the actions an administrator on this server turned on (all off by default), only while workload controls are on here, only with a request signed by that server's root process and a single-use number this server issued less than 60 seconds before, and only when this server's own checks pass. The request names a fixed action, never a command. Every request and its outcome is recorded on both servers. A MOS system update cannot be asked for.

A linked server can ask for this server's placement tags (D-067), a short list of words an administrator set here, signed by this server's root process; they decide whether moves may come here and are never used to start or move anything.

Placement tags and rules are local administrator settings. Use descriptive labels without passwords, user information or confidential names. D-167 checks the complete record, private directory and file permissions before reading or updating. Invalid input values, file contents and storage paths stay out of the error. A signed list containing malformed or duplicate entries cannot establish the absence of a forbidden tag. An empty list remains different from an unavailable report.

A linked server can also ask for the list of servers this one is linked to (node IDs, host names, key fingerprints, addresses), only when its administrator chooses **Ask linked servers**, and can leave a suggestion to remove a third server when its administrator asks it to tell the others. Neither adds or removes a link; both must be signed by that server's root process (D-066).

If you turn on the offline notice (Manage → Notifications, off by default), the server also asks each paired server once a minute whether it is there. The answer holds the node ID and whether that server sends offline notices, nothing else. See [ALERTS.md](ALERTS.md).

Anyone who can open the MOS WebUI page of one server sees these numbers for all paired servers. A MOS user who is not an administrator cannot: MOS refuses every request under `/api/v1/mos/`, the plugin query interface included, to anyone but an administrator, before the plugin runs (read from MOS's source, D-064; still to be seen once on a real server).

### Standalone Docker comparisons

The local desktop action checks the MOS administrator session before the first read and again before returning a report. There is no peer action. One check can run at a time. The agent uses the local Docker socket with fixed CLI arguments, an empty configuration location, bounded output and a deadline. The two MOS files it reads are the selected template and the local startup list. It refuses linked or oversized files. A template alone cannot select a directory to inspect.

Only after the template and runtime bind mappings agree can D-165 inspect directory metadata under one mounted pool. It opens directories by descriptor, rejects links, mount crossings and known aliases, and repeats the identity and device checks before returning. It never enumerates the contents of a bind or reads its files. Docker renders counts and presence flags for execution settings locally. No environment, command, user, working directory or health check value is requested in command output. Matching counts leave the actual values unverified.

When Docker reports added bind destinations, D-148 can also examine directory names and metadata in the standard local `overlay2` store. It never exports the container, opens files in those layers or retrieves the filesystem identifier. It requests exit facts separately and reduces a runtime error to a flag inside the Docker CLI. Process IDs, runtime diagnostic text, attribute values and backing paths stay out of the response.

The template can contain secrets. Comparison happens in memory. The response contains a coarse state, counts and fixed findings. Names, paths, ports, label values, environment values, image identifiers, native errors and changed file names stay out of the report. The page excludes the private selection and results from its text export. This does not hide existing workload inventory or prevent someone with access to the local browser from reading the screen.

The dependency check includes stopped containers. It compares paths and namespace references across at most 128 containers. Aliases for the same filesystem, an unseen mount, a later restart or a change between reads still require independent controls at transfer time. The check gives no permission to move or resume a container.

### VM comparisons

An administrator can compare a local guest with a linked destination that permits inventory. The destination receives a signed request for host capabilities. If the administrator enters a CPU model, that name also goes to the destination. The request excludes the guest name, guest ID, disks, IP addresses, device configuration and XML. The destination can report a count of explicitly listed CPU features. The list itself stays local.

D-150 adds available memory and selected pool space in whole MiB to the signed inventory reply. Pool names, paths, mount records and guest requirements stay local. The receiving server checks the caller’s inventory grant again after measurement. The source rechecks the same administrator login before contacting the peer and before displaying the comparison. The list and local folder checks also require a current login after the reads.

Both servers restrict the model to a short identifier, construct a fixed XML document in memory and supply it to the local read-only libvirt command on standard input. The result describes the host CPU. Missing or unrecognized output is inconclusive. The administrator's results are omitted from copied views and cleared when the selection changes.

### VM ownership under development

The internal disk installer requires native exclusion of starts and writers. It never overwrites an existing disk. A private receipt identifies the approved temporary object through the rename and access change. Recovery reopens only the expected object, rechecks the approval and hashes every byte. The source rechecks before relinquishing and the destination rechecks before accepting. Missing evidence leaves the guest blocked. A retained disk needs a separate explicit approval before it can ever be removed.

The offline disk code requires a matching durable fence before reading guest bytes. It binds the full supported layout, transaction, length and content digest together. The two local filenames and bridge names can differ. Network equivalence and guest CPU compatibility need independent verification. The [advisory file lock](https://www.man7.org/linux/man-pages/man2/flock.2.html) coordinates cooperating processes only. A native writer must be excluded separately.

Only a private file in a verified destination directory receives bytes. The staging marker binds the transaction, offer, mount, parent and file identity. Reopening a partial copy requires the original marker and file. The receiver independently checks the entire content before acknowledging it. An interruption confers no rights on either server.

D-124 tests an end-to-end TLS 1.3 stream for one stopped guest disk. Each main process must see the original approved peer, permissions and offer. Both sign the connection binding in their own role. The ordinary network helper cannot sign these messages. The two nodes recheck permission during the copy and at each ownership transition. Revocation cannot recall data already delivered or in flight. The destination must independently protect the received data and any backups.

D-126 requires agreement on the task request ID, initiating server, both placements and the exact disk offer. When a third server requests the move, check its workload permission independently on both endpoints. Revoking and restoring the permission still invalidates an earlier order. Each local decision uses a private file containing only two hashes. Review, cancellation and replacement are conditional on the previous generation. A service restart can resume only after the local task, current access and saved revision are verified again. A host reboot requires fresh checks. A whole-system rollback, storage encryption and backup access require separate controls.

D-127 keeps the order, content digest, account binding and local decision revision in private task inputs. Public task details can identify the workload record, transaction, task and destination. They exclude disk paths, account bindings, decision hashes and raw relay errors. Account verification requires a current interactive MOS administrator session at each endpoint. Signing in again under a different account with the same name cannot resume that task. The tests exercise simulated MOS replies. The service must also verify its native platform and transport on real systems before enabling VM transfers.

D-128 binds a short signed request to an independently resolved order on each VM endpoint. The network process sees the request ID, an order digest, temporary tickets, task IDs and traffic timing. A ticket requires the same initiating peer and local review. Reviews expire after five minutes. Each server retains at most eight pending tickets per initiator and 128 overall. A missing reply can leave an accepted task. Look up both receipts under current authority before deciding how to recover.

D-129 carries the stopped guest stream in two directions through existing network proxies. Each endpoint signs the request for a fresh, single-use stream from the other endpoint. The main processes check the inner TLS session, the order and each other’s signatures before copying the disk. A helper can see temporary stream identifiers and ciphertext. The order does not authorize a caller to choose an address or a file. Completion requires the VM ownership protocol. The tests exercise these components together in one process with synthetic identities.

D-133 stores a stopped move order in the same private pool directory as the ownership records. The order includes member, workload, transaction and request identifiers, the disk length and content digest, placement commitments and an epoch. Restrict backups accordingly. Lookups verify the boot, authority directory, file identity and local placement. The checksum detects corruption. Trust depends on independently enrolled local configuration, protected storage, a current task and separate administrator decisions. A missing order blocks the worker even if the task survives. A reboot requires fresh review and reconciliation. There is no automatic pruning of the private order history.

A committed release can only replay its grant for that exact transfer. Ignore a file without its receipt or a receipt without the matching ownership record. The destination verifies the installed disk again before accepting. If a guest has already run or the disk has changed, a retry can remain blocked for managed recovery. A lost reply never authorizes the source to run. No shipping listener or VM action uses this stream.

D-156 checks a Linux read lease on the original source disk before denying new starts, while measuring and sending, and during the final ownership decision. A conflicting write request invalidates that read even if the bytes stay the same. Recheck the descriptor around each read, so an absent notification cannot authorize data. A committed grant remains subject to the same replay rules. This protection ends with the lease. Independent exclusion of native starts and other writers is still required.

D-157 holds the completed destination disk under a fresh read lease through installation and again when accepting a grant. A direct return also checks the retained disk during preparation. Check the staged name and marker around the receipt write. After a waiting approval, verify the final name, receipt and registration before accepting ownership. Keep the directory protected from independent changes. A lease does not prevent renaming a file.

The saved layout check for stopped guests never opens the disk. A separate local verifier requires a matching administrator-approved name, UUID, network, raw disk location, size and runtime account. It checks the mount root and each parent before opening a child. A non-root pool owner can normally rename a directory even if that directory belongs to root. Leave the mount root and existing folders unchanged.

By default, refuse a non-root pool owner before inspecting the disk. A separate D-112 review can identify one immutable, root-owned directory directly on a MOS-owned ext4 pool. The runtime user has traversal alone. Check the mount, identity, immutable flag and access list again on each use. The pool owner can still deny access. The checks cannot protect against a privileged administrator removing that flag or restoring the entire disk. The dashboard check is local, excludes paths and account IDs from responses and saves no approval.

The two dedicated disk directories must give the runtime user traversal alone. Only the disk grants that user read and write access. The verifier checks the complete [Linux access list](https://github.com/torvalds/linux/blob/master/include/uapi/linux/posix_acl_xattr.h) and rejects additional extended attributes. It uses [openat2](https://www.man7.org/linux/man-pages/man2/openat2.2.html) to disallow symbolic links and crossings into another mount. The resulting local digest includes mount and inode identities. A changed mount after reboot needs fresh verification. The digest does not establish disk contents or exclude concurrent writers.

The VM ledger refuses a new launch if a start attempt is outstanding or the local registration no longer matches. A missing notification or a timeout never frees the reservation. Its two records can detect independent damage or rollback of one copy. An entire host restored to an old snapshot still needs external isolation and reconciliation. The container transfer API rejects VM grants.

D-114 models a dedicated hypervisor with a closed guest list. A trusted launch requires two synchronous checks from the same local root process. Unknown guests, changed disks, saved-state restores, incoming migration and attach are refused. Reconnect and shutdown events confer no authority and cannot clear an outstanding launch. Domain input never supplies the administrator’s local approval. No XML or raw error is returned to the caller.

D-115 adds a standalone qualification binary. It accepts no configuration through command arguments, environment overrides or peers. The private boot list includes guest identifiers, local disk names and sizes. Keep this file private. The checksum detects damage. Its trust depends on the root-only directory, the current boot and the independently pinned authority directory. Loss of either record blocks new execution. There is no automatic catalog regeneration or ownership reset.

D-116 records the exit of one identified process through a [kernel process handle](https://man7.org/linux/man-pages/man2/pidfd_open.2.html). A PID, domain name, missing file or shutdown notification cannot establish exit. The observer verifies the same executable, runtime account, domain ID, service invocation and open file against local authority. Successful observation records exit while retaining the launch reservation. Releasing it requires a separate stopped check against the same reviewed revision, repeated under exclusion. If the process exited before observation, preserve the reservation for investigation. No peer can invoke recovery.

D-153 provides a separate, uninstalled observer for local qualification. A private anonymous pipe supplies one guest name. Progress messages contain no guest data and give no permission. A missing or full status reader cannot block observation. The observer holds the original catalog file, directory, authority location and process reference. It can wait up to two seconds for the original ownership lock after exit. A different lock or catalog file, cancellation, or a changed attempt prevents the write. No write or exit check is retried. Keep the restriction in place on any uncertain outcome and consult the durable record. The launch checks remain nonblocking.

D-118 adds local live migration records. A destination may receive state only into a verified separate replica. Treat any permission to run or write through a second path as a blocker. The receiver must stay paused until the exact source has stopped, relinquished its writer rights and durably committed the handover. Loss of contact, a missing PID or an incomplete or missing authority record cannot resolve a transfer. The local transition checks assume a trusted native observer and authenticated sender. There is no live transfer endpoint. Filesystem locks alone cannot exclude hypervisor operations. Reverting the entire machine and its ledger together still requires independent isolation.

D-135 authenticates one expected live reply at a time. Both privileged processes must independently agree on the complete plan, request, initiator, role and phase over a fresh pinned TLS 1.3 session. Check the saved peer grant and any separate initiating member at both ends. The sender reads the reply from its current ledger. The receiver verifies the matching stage before returning it. A transport acknowledgement cannot transfer ownership. A new connection must repeat the checks even after a lost reply. Never recover a copy dispatch from a message. The data path, native process checks and local administrator approval remain separate requirements.

D-136 consumes one source dispatch for two independent TLS 1.3 connections. The protected workers must match the exact slot and approved byte limits for VM state and one full disk replica. Validate both peers and purposes before admitting the receiver. Check both local grants and durable state on each record and once per second while idle. Any failed path closes both. A disconnect can leave an admitted receiver, so require process exit and a fresh isolation check before cancellation. The local socket provider must prove the precise native endpoint under exclusion. Never forward a management connection or interpret stream completion as permission to run.

D-137 checks the kernel credentials, socket type, expected local path, direction and the socket peer’s own process handle against the independently pinned QEMU. Recheck the boot catalog, active and inactive XML, exact open disk and service before releasing the descriptor. A paused receiver also needs the migration reason. Missing support, unexplained ownership or a passed listener created by another service blocks transfer. This requires trusted local socket provisioning, continuous native exclusion and separately approved ownership decisions. A process can pass a descriptor to another process. Socket credentials cannot exclude that risk on their own.

D-138 requires a preconfigured, service-owned runtime directory with mode `0711`. Each request gets a new private subdirectory. The source grants the reviewed runtime UID only traversal and connection to the two named sockets. The receiver grants temporary traversal and creation until both sockets are bound. Revoke access on the pinned directory before connecting to either receiver socket and before cleanup. A stale directory blocks reuse. Existing connections and processes sharing the runtime UID require separate native isolation. Incomplete release evidence leaves the private directory for local recovery. No native driver is configured.

D-155 records a digest in a private file beside each request directory before opening access. The recovery helper requires the approved local registration, the same request and plan, the original files and an uncontested directory lock. It can remove the recorded directory grant, including an entry whose mask was cleared before a second interruption. A changed or missing record requires local investigation. Existing connections may still carry data. Keep the guest fenced and obtain independent native evidence before any cleanup or further move.

The current plugin installs no VM hook. Before enabling transfers, verify every execution path, including native starts, autostart, saved state and restores. The [libvirt hook lifecycle](https://libvirt.org/hooks.html) distinguishes preparation, launch, restore and migration. A hook must avoid calling back into libvirt. Resolve ambiguous launches outside the callback and keep the guest blocked during investigation.

### Host preparation under development

D-113 limits local hardware previews to a verified MOS administrator over the sealed desktop channel. The page displays device identities locally and excludes the review from copied reports. Read-only queries use bounded output and fixed arguments. They cannot establish exclusive ownership or safe recovery. No native change provider is enabled.

D-154 distinguishes tagged and untagged bridge requests. Each kind has a separate approval and confirmation. The preview compares the saved MOS port assignment and two live observations. It reports a missing or conflicting assignment without exposing the saved configuration, host addresses or unrelated ports. An empty address list cannot prove that a port is spare. A native provider must verify all host roles, the switch and an independent rollback path before any network change.

D-149 checks the saved pool index through a pinned regular file with bounded reads and rejects ambiguous registrations. The administrator sees the selected disk identity and capacity locally. Filesystem and partition identifiers, registration fields, mount paths and native output stay out of previews, receipts and reports. An already mounted pool grants no approval. Disk exclusivity and workload placement still need independent evidence.

D-152 compares the disk and its partition separately with the current kernel mount table. Missing fields, hidden or conflicting targets and mismatched observations prevent approval. A private preview may report a mount count. Additional mounts cannot produce a verified mount receipt, even when the registration matches.

The host controller checks the original MOS login again after reservation and before submission or network confirmation. A mixed pool and network result must stay under inspection. Keep rollback armed until the network change alone has been verified.

Tests exercise single-use reviews bound to the administrator, session, node, boot, hardware, proposed effect and preceding operation. Initialization requires a separate review and exact disk identity. A local record survives service restart. Its digests and state are separate from the workload queue. An unknown outcome blocks further changes until the original operation is inspected. No worker retries a host change. An interrupted network operation can only be verified after the confirmation step was recorded.

## Lock pairing when you are done

After removal, another server cannot restore the link by introduction. The registry writer retains node IDs and public key fingerprints in its private history. Pair directly and compare fresh codes to rejoin. Verify the resulting summary access before granting control. This protection depends on a current, intact identity record. Restoring an older state directory can also restore an earlier trust decision. Keep restored nodes isolated until membership and workload ownership are reconciled.

Pairing starts closed. Unlock only on the servers involved. Each window lasts at most ten minutes. Once every server is in the cluster, choose **Lock pairing** on each one. A locked server refuses all pairing requests and all automatic links, so the two things an unpaired or compromised machine could still try (asking for your approval, or being introduced by a paired server) stop at the door. Existing links keep working. Unlock only for as long as it takes to add or replace a server.

A lock protects the server it is set on. Lock each member. A locked server stops broadcasting its name, address, public identity and version, and declines discovery probes. It keeps its TLS listener and authenticated links. Other machines can still detect the service, see its public certificate or remember an earlier announcement. Use a trusted network.

## Choices made on purpose

- **Direct requests need approval on the receiving server.** An introduction from an existing peer can also create a link while pairing is unlocked, as described below.
- **Automatic introductions are opt-in.** Without an explicit `acceptIntroductions: true` setting, a pairing creates only the requested link. Enabling this setting lets trusted peers introduce additional members during open enrollment, without a separate code. Removing a link affects the two servers involved. Review existing links after an upgrade.
- **A paired server is trusted.** A paired server that is taken over can introduce another server to members that explicitly accept introductions and have pairing open, and can use whatever controls you enabled for the cluster. Pair only servers you administer.

## The part that talks to the network is not root

Built after 0.9.14, in 0.9.15; not yet run on a MOS server. The agent runs as two processes. Everything that listens on the LAN, reads packets from it or connects to another server runs as an unprivileged user with no access to the node's private key, the state files, the pools or the workloads. The root process keeps those and answers a short, fixed list of requests from the network process, checking each one as if an attacker had written it. A mistake in the network code is therefore no longer a root compromise of the server. With pairing locked, even a taken-over network process cannot add a server. Details, including what such a takeover would still allow, are in [PRIVSEP.md](PRIVSEP.md). In 0.9.15 one thing it would still have allowed mattered for workloads: while workload controls were enabled, it could have made this server start a workload that another server still ran, or let a removal of retained data delete the only copy (OL-052). **That is closed in the version after 0.9.15:** the root processes of two servers now sign their control messages for each other, and the network processes only carry them, so a taken-over network process can neither hand its server a workload in another server's name nor fake another server's answers during a move. The price is that workloads move only between servers that both run a signing version: update every server first. It is still good practice to keep workload controls locked when nothing needs them and to look at a moved workload before removing retained data.

## Checking storage encryption

**Check encryption** is an on-demand local administrator action. It checks existing mount and folder metadata without reading identity files or changing storage. A missing or replaced directory, an unfamiliar device stack, or a status that cannot be verified gives **Unknown**. A log written outside the pool is identified separately. The response contains only categories. A changed server, restarted agent, changed pool or failed check clears the previous display.

The probe uses the local mapping name from the kernel for two fixed status tools. Local users who can inspect processes might see that mapping name. Raw output, paths, hardware identifiers and program errors stay out of the response. The result is excluded from copied views and reports. See D-159 for the supported mapping and limitations.

### LXC moves from an encrypted pool

The source probes the selected LXC mount again during planning and execution. An unknown source cannot authorize a new move. When active LUKS2 is detected, both nodes must verify the workload pool and plugin state. The initiating node shares the requirement with the paired destinations it asks. A positive answer confirms the check. An authorized planner can therefore infer the protection requirement. Device identifiers, keys and native command output stay local.

Protected requests require separate signed routes and the same requirement in the body. A saved profile, move intent and ownership record retain it through a restart. Check both versions before moving. An older initiating node cannot supply this guarantee. A peer administrator, compromised kernel or storage change between checks is outside this guarantee. See D-160 for limitations.

### Compose projects on an encrypted pool

The same protection requirement applies to managed project data. The source resolves named volumes on the selected pool. Existing mount checks still restrict the application folder and bind data. A separate grant prevents a protected project from being treated as an LXC container or a VM. Older senders cannot request this protection. Update both servers.

The plugin keeps its templates and start permissions in private folders. It rejects extra links, unexpected owners, public permissions and changes to saved content. It can reuse an existing private file with matching contents, including a read-only permission left by activation. See D-161 for the checks and the remaining limits.

## Stored node identity

Keep the original identity directory private. The agent checks ownership, link count, file type, size and permissions before using the files. Startup may remove other users’ read access from a matching key. Peer operations cannot perform that repair. If the record and key disagree, or a usable key remains without its record, keep the directory intact and investigate before restarting. A restored copy of a complete identity can impersonate the original server. Protect backup access and never run two installations with the same identity.

## Private LXC and Compose transfers

An LXC move plan and the source placement check can disclose the backup count to a requester with workload access. The local process compares a bounded listing for this container using filenames, modification dates and sizes. Only the count leaves the comparison. The review digest stays in memory and expires with the review. A backup operation and a change in the listing are separate checks. MOS may return an empty list if storage cannot be read. External archives can exist outside MOS and older ones may lack the start guard.

An export or incoming prefix must be a private regular file with a single link, owned by the agent and on the approved mount. The agent pins the file before data access, refuses shared or redirected files, and checks the same object again before native preparation. A source archive has a bounded length and a stable modification and change time. Cleanup skips unsafe files and receipts.

During streaming both ends check local lock and session continuity on each read. They check the link permission revision, file and mount at the first read and after 4 MiB or one second of active reading, whichever comes first. The source also checks the exact ownership transaction. Active sessions are checked against MOS again at 15-second intervals during reads. A permission change can leave bytes already buffered or sent within the interval. The destination checks the signed manifest and current authority before preparing a workload.

These controls do not encrypt the on-disk archive, protect a compromised administrator account or recall data already delivered to a peer. Protect the pool, backups and accounts separately.

For a new evacuation the destination adds an opaque revision to each signed placement answer (D-151). The two servers compare local profiles, permission changes and current network and storage mappings. The source keeps the comparisons in memory for this execution. The task records the affected workload and reason. It omits the revisions, Compose content and backup filenames. A preview grants no right to move anything. Available capacity is measured again for each move and can change during a transfer.

## Local task history and logs

D-139 shows live archive counts only for a currently running transfer. Local control reads and signed requests from links with current workload permission may see them. Inventory alone grants no byte counts. The source does not journal measurements or write them to support reports. A counter, percentage or estimate never grants ownership or permits a start.

The task database holds queued inputs, operational history, recovery information and audit records. MOS NodeControl opens it inside the private task directory. It requires owner-only access (0600) on the database, the write-ahead log, the shared-memory file and any rollback journal. It verifies existing entries before SQLite handles recovery and checks the files again after initialization. The current and previous operational logs use the same file mode, including when logging to the temporary fallback directory.

An upgrade can restrict older files that had group or other read permission. The check requires a regular, singly linked file owned by the agent account, with no group or other write permission. A link, pipe, redirected mount below the opened directory or unexpected owner blocks use. Changing permissions cannot revoke access through already-open descriptors or remove old copies. Use protected storage and restrict access to backups. File permissions alone provide no encryption.

## MOS's folders are used as MOS made them

Built on 2026-12-06 (OL-061, D-044); not yet run on a MOS server. A move needs the root part of the agent to read, archive, unpack and delete workload folders on the pool. MOS makes some of those folders writable by others: the pool's folder belongs to its `mos` account, the `lxc` folder is writable by everyone and container folders by their group. The plugin does not change them. Instead it opens every folder one step at a time without following links, checks the folder it actually opened, and works through that open folder from then on, so a renamed or swapped folder cannot redirect it. Its own folders on the pool belong to root with mode 700, and it refuses one that does not (it never "repairs" a folder someone else may have made). Before and after each call to the LXC or Docker tools, which take names, it checks that the names still lead to the folders it checked, and stops with the workload fenced if not. What it cannot prevent: a local user swapping containers inside MOS's world-writable folder and swapping them back during a single tool call; see [THREAT-MODEL.md](THREAT-MODEL.md).

## What is not done yet

In the order we plan to do it:

1. **Address changes.** Done on 2026-12-05, released in 0.9.15: a paired server whose LAN address changes tells the others, and each of them records the new address only after connecting to it and finding the same key there ([PAIRING.md](PAIRING.md), "Address changes"; D-028). A link with a 0.9.14 server still has to be removed and paired again.
2. **Audit entries for pairing.** Done on 2026-12-05, released in 0.9.15: each server records pairing requests, approvals, declines, added and removed servers, lock changes, workload-control changes, approved profiles and tasks, and the Activity view shows every server's record with its source. Entries name a role ("Administrator on server X"), never a MOS user (D-027).
3. **A longer code** as an option for less trusted networks. Done on 2026-12-05, released in 0.9.15: `"longPairingCode": true` makes every pairing with that server use a 10-digit code, never shortened for an older server ([PAIRING.md](PAIRING.md), "Longer code"; D-029).

## Reporting a problem

Review the redacted JSON before sharing it. Versions, health and counts can help identify a deployment. This preview uses a fixed set of fields, server aliases and labels. It requests no activity timeline. Cached details for an unreachable server do not contribute workload counts. A failed status check leaves the preview available with missing readings marked null. **Copy this view** and the separately confirmed **Private diagnostics** can include identifying data. Keep both private.

Open an issue on the repository. Leave out addresses, host names and keys, or ask for a private channel first.
