# Discovery and pairing protocol

How MOS NodeControl servers find each other on a LAN and become paired, as built in 0.9.9. The operator's view is in [OPERATOR.md](OPERATOR.md); the threats are in [THREAT-MODEL.md](THREAT-MODEL.md). Example addresses here are neutral (`10.0.0.0/24`, hosts `nas-a`, `nas-b`, `nas-c`).

## Summary

1. Each server picks its **cluster address** by itself: the private IPv4 address of the interface that holds the default route.
2. Choose **Unlock pairing (10 min)** on each intended server. While open, each server **announces** itself on the LAN with a signed UDP multicast packet. The page lists what it hears under **Servers on this network**. **Scan network** finds servers on networks that drop multicast.
3. The operator clicks **Pair** next to a server. The two agents talk directly over TLS and each shows the same six-digit **code**.
4. On the other server, before either window closes, the operator compares the code and clicks **Codes match · Approve**.
5. Both pages show the direct link. By default every other link needs its own comparison and approval. Administrators may explicitly enable automatic introductions for a trusted group.

Trust is unchanged: Ed25519 node keys, pinned by fingerprint, mutual TLS 1.3 for all enrolled traffic, private-LAN literal addresses only, and an administrator's approval on the receiving server.

## Cluster address

- Chosen automatically when the node has an identity and no saved address: the single private IPv4 address on the interface with the lowest-metric IPv4 default route (`/proc/net/route`).
- Interfaces whose names start with `docker`, `br-`, `veth`, `lxcbr`, `virbr`, `cni`, `flannel`, `tailscale`, `wg` or `zt` are never used and never offered.
- With no default route, two default routes of equal metric, or several private addresses on that interface, nothing is chosen and the page asks. The agent retries for the first ten minutes after it starts, and whenever the page loads.
- The address can be changed until the first pairing. While the server has no peers, a saved address that is no longer assigned to it is replaced by a fresh automatic choice.
- A paired server that loses its saved address (a new DHCP lease) takes the one clear new answer by the same rule, and the paired servers follow: see [Address changes](#address-changes).
- Setting the environment variable `NODECONTROL_LAN=off` for the agent disables the automatic choice, the listener and discovery together. The test suite uses it; an installed plugin never sets it.

## Peer listener

The TCP listener on the cluster address (port 9443) now runs as soon as the node has an identity and a cluster address, even with no peers. The TLS handshake requires a client certificate and accepts any well-formed self-signed Ed25519 certificate. Enrollment is checked per request:

| Routes | Who may call |
|---|---|
| `/v1/pair/*` | Any certificate (rate-limited, size-limited) |
| Everything else (`/v1/node`, `/v1/metrics`, `/v1/control/…`, `/v1/peers/introduce`) | Enrolled pins only; anything else gets `403` |

`/v1/metrics` (0.9.12) is read-only and carries the system figures for the cluster dashboard; its shape and what it reveals to paired servers are in [CLUSTER-DASHBOARD.md](CLUSTER-DASHBOARD.md). It takes no part in pairing, and a locked server keeps answering it for its existing peers.

The listener holds at most 128 connections at a time; further connections wait.

## Discovery

- **Transport:** UDP multicast group `239.255.90.43`, port 9443, TTL 1, on the cluster-address interface only. Packets are sent from the cluster address.
- **Announcement:** sent at start, every 30 s (±5 s), and in reply to a query (at most one reply per 2 s). JSON, at most 1200 bytes:

  ```text
  {"body": base64(JSON), "signature": base64(Ed25519 signature over body)}
  body = {"proto":"mos-nodecontrol/discover/1","type":"announce","node_id","hostname",
          "endpoint","fingerprint","public_key","plugin_version","issued","nonce"}
  ```

- **Query:** `{"proto":"mos-nodecontrol/discover/1","type":"query","nonce"}`, unsigned. **Refresh** on the page sends one.
- **A receiver drops a packet unless** it is within the size limit, valid JSON, the right `proto`, correctly signed, `sha256(public_key) == fingerprint`, `node_id` is a version-4 UUID, it is not our own node, `endpoint` is a literal private address with a port, the endpoint's IP equals the UDP source IP and lies in our cluster address's subnet, and `hostname` is a host name: 1 to 64 letters, digits, dots, hyphens or underscores, starting with a letter or digit. A server replaces other characters in its own name with hyphens before announcing (an empty result becomes `mos`).
- **Clock:** an otherwise valid announcement whose `issued` is more than 10 minutes from the local clock is kept and shown as "Clock differs", and cannot be paired until the clocks agree.
- **Cache:** in memory, at most 64 servers, each forgotten 100 s after it was last heard. When full, new servers are ignored until an entry expires. One node ID seen with two keys shows both as "Key changed" and neither can be paired until one expires.
- **Setting:** `discovery` (boolean, default `true`). `false` stops sending and receiving.
- **Scan network:** on request, at most once a minute, the agent tries TCP port 9443 on every address in the cluster address's subnet (at most the /22 around it, 1022 addresses; 32 at a time; 400 ms connect timeout) and asks each one that answers for `GET /v1/pair/hello`, which returns the same signed announcement. The announcement must match the TLS certificate's key and the address that was dialled.

Discovery only suggests where to connect. A forged announcement cannot pair anything: pairing is protected by the code below.

## Pairing

A is the server where the operator clicks **Pair**; B is the server that approves. Fingerprints ("pins") are the SHA-256 of each node's Ed25519 public key, in hex.

| Step | Message | Checks |
|---|---|---|
| 1 | A → B `POST /v1/pair/request`, signed: `{proto:"mos-nodecontrol/pair/1", type:"request", from, hostname, public_key, to, commitment, issued}` | B: signature; key matches the TLS certificate and `from`; `to` is B's pin; `from.endpoint` is a private literal whose IP is the connection's source IP; `issued` within 10 minutes; A is not already enrolled; limits |
| 2 | B → A, signed: `{type:"challenge", id, nonce_b, to, hostname}` | A: signature by the pinned key; `to` is A's pin |
| 3 | A → B `POST /v1/pair/reveal/{id}`: `{nonce_a}` | B: `SHA-256("mos-nodecontrol/pair-commit/1" ‖ nonce_a) == commitment`; within 30 s of step 1 |
| 4 | Both compute the code. After saving the request, B lists it on the page and may send a fixed MOS reminder with no name or code | |
| 5 | B's administrator clicks **Approve** (or **Decline**) | B enrolls A |
| 6 | A polls `GET /v1/pair/status/{id}` every 2 s (answers: `pending`, `approved`, `declined`, `expired`, `cancelled`, `linked`, `locked`, `gone`). When approved, B returns signed `{type:"approved", id, peer, public_key, nonce_a, nonce_b, to}` | A: signature; key equals the pin it dialled; nonces match; endpoint IP equals the dialled IP. A enrolls B |
| 7 | A makes its first enrolled request to B (`GET /v1/node`) | B shows "Paired"; both run introductions |

`commitment`, `nonce_a` and `nonce_b` are 32 random bytes each (the commitment is a hash of `nonce_a`).

**Code:** `SHA-256("mos-nodecontrol/pair-code/1" ‖ pin_A ‖ pin_B ‖ nonce_a ‖ nonce_b)`, with the pins as 64 hex characters; the first 8 bytes as a big-endian integer, modulo 1 000 000, shown as `123 456`.

**Why the commitment.** Without it, an attacker in the middle who answers A last could try nonces until both sides showed the same code. A commits to `nonce_a` before it sees `nonce_b`, and B chooses `nonce_b` before it sees `nonce_a`, so neither side (and nobody between them) can steer the code. An attacker who substitutes a key gets a matching code once in a million attempts, and each attempt needs an administrator's click.

**Limits on B:** request body at most 8 KiB; at most 8 waiting requests in total (the requesting side may have 32 waiting); one per requesting key (a new request from the same key replaces the old one); at most 5 requests per source address per minute; a commitment is never accepted twice while the request it came with could still be valid.

**Lifetime.** A request lasts up to ten minutes, limited by the original local pairing window on each server. Decline on B or Cancel on A closes that server's request. Cancellation also tries to withdraw the remote request. A lost reply or a prior approval may leave a request or link on the other server. Check both sides. A delayed approval cannot enroll the sender after cancellation, replacement or expiry.

**Saved state (D-123).** The main process writes `pairing.json` with mode 0600 and confirms the updated worker copy before reporting success. A network worker restart can resume a request within its original window. Restarting the main process closes enrollment. A failed write closes admission and calls for a fresh pairing window after storage recovery. If an approval already added a link, its local grant persists. Check both ends before trying again. On the next expiry check the server removes expired code inputs from a one-sided approval. Removing the link prevents a fresh status request from retrieving its approval.

**One-sided result.** If B approves but A never finishes (for example A was switched off), B keeps A enrolled and shows "One-sided pairing". Remove the link on B and pair again.

**Late replies.** After checking a signed approval, A must still hold that exact outgoing request. It checks the request lifetime and local window again and adds the peer before releasing the request lock. If cancellation or replacement wins first, the late approval leaves the local registry alone. If admission wins, cancellation reports that the request is no longer waiting. The main process checks the original local window under the registry lock on both A and B. Closing and reopening pairing cannot authorize a previous direct request. The window identifier stays local.

**Errors** returned on pair routes are fixed strings; input is never echoed. Logs carry node IDs and fingerprints, never nonces.

## Longer code

On a network you trust less (a shared LAN, many unknown devices), a server can ask for a 10-digit code: `"longPairingCode": true` in its `settings.json` (D-029; since 0.9.15). A swapped key then matches by luck once in ten billion attempts instead of once in a million.

- The request carries `code_digits` (6 or 10): what the asking server wants at least. The challenge carries the length that will be used: the longer of the request and the approving server's own setting. Both fields are inside the signed messages.
- The long code is `SHA-256("mos-nodecontrol/pair-code/2" ‖ pin_A ‖ pin_B ‖ nonce_a ‖ nonce_b)`, first 8 bytes as a number, modulo 10^10, shown as `123 456 7890`. Both pages say "10-digit code" next to it.
- It is never shortened. If the other server is on 0.9.14 or older, pairing is refused with a message that says which server to update. Two servers with the setting off pair as before, also with 0.9.14.
- **Pair selected** uses the right length for each server. Introductions carry no code and do not change.
- **Requests saved before the setting was turned on** (in `pairing.json`, with a 6-digit code) do not survive the restart that turns it on. On the approving server a waiting 6-digit request is closed when the agent starts and cannot be approved; the requester then hears that the request is gone. On the asking server a waiting 6-digit request is withdrawn: it tells the other server to cancel it (best effort) and the page says why. A request the other server had already approved is not completed here either; remove this server there and pair again. Requests the administrator had already approved on this server stay approved. (Since 2026-12-06.)

## Keeping a comparison current

Compare each code on the two secure pages. The agent omits the code after local approval, on expiry or when the original window closes. The page clears comparisons when hidden or unable to refresh. Use **Check pairing again** to read the current state. Before sending approval, the page checks the same request, endpoint, name, fingerprint, code and code length. A changed request needs a new comparison. An incomplete link can still appear as a warning after the code disappears.

## Selecting servers

1. Open **Manage → Pairing** on each server over HTTPS. Choose **Unlock pairing** on both and check the address of each server you want to link.
2. Choose **Pair** or **Pair selected** on one screen. Compare the entire code for each server on both screens. Approve on the receiving server only if the codes match. Decline a mismatch. If you switch sections during an approval check, compare again before approving.
3. Read **Link results** on the original screen. **Check links again** refreshes the local list without sending another request. A link can be recorded here while the other server is still unreachable. Check the other screen before relying on it. Follow any one-sided warning before trying again.

Lock pairing on both servers when finished. New links share a health summary. Review each server under **Linked servers** before granting inventory or control.

The page sends the reviewed list of names, addresses and full fingerprints in the sealed administrator request (`pair-selected`). It never selects late arrivals. The agent validates the entire selection against current discovery before starting. Empty, duplicate, changed or ineligible selections send nothing. Each selected server gets a separate TLS connection and a separate result. A stale page using `pair-all` must be reloaded. The console command `nodecontrold pair all` remains an explicit request for every eligible server. Servers shown as key changed, clock differs or incompatible are skipped, and so is any server that already has a request waiting in either direction. Nothing about the exchange differs from a single **Pair**: each server gets its own random values, its own code and its own approval. At most 32 requests can wait on the requesting server.

It is deliberately not one multicast packet with one code. The code must contain a random value from the receiving server, fixed before that server learns the requester's value; a code that came from the requester alone could be learned by an attacker posing as one receiver and replayed to the others.

On a server that is already in a cluster, the same action reaches only the servers that are not paired yet, so it serves as "add the new server".

**Requests that are no longer needed close by themselves.** When two servers become linked another way while a request between them is waiting (usually by an introduction after the first approval of a batch), the receiving server closes the request and answers `linked` on the status route, and the requesting server stops asking. Both pages say so.

## Pairing lock

New installations and upgrades from the older, untimed setting start closed. Existing links, address updates and workload control settings are preserved. Choose **Unlock pairing (10 min)** on each intended server or run `nodecontrold pair unlock`. The deadline uses the server clock. Restarting the plugin closes enrollment. A restart of only the unprivileged network worker preserves the original deadline. Repeated unlocks, a successful pairing or a page refresh cannot extend it. Close early with **Lock pairing** or `nodecontrold pair lock`.

The `pairing.lock` file in the state directory is a private, atomic permission record. A missing or empty file, an old lock, invalid data, a symlink, a time before opening or a time at or past the deadline means locked. Older builds treat the presence of a timed permission as locked. In split mode the main process owns the deadline and checks it independently of the network process. The helper can still sign an approval reply for an enrolled peer. It refuses discovery signatures and new handshakes for enrollment while closed. TLS connections remain available.

Each direct request belongs to one local window. The code expires no later than its deadline. If either side expires or is locked, open a new window and send a new request. Pending requests from an older release cannot carry over. The receiving server can still finish telling an already approved peer about its decision.

While locked, a server:

- refuses invitation creation, invitation acceptance and every registry addition. Lock changes serialize with registry writes. Revoking an existing peer remains available.
- answers `POST /v1/pair/request` with `403 locked`, before reading the body;
- answers an introduction with `409 locked`, which the introducer treats like any refusal (the other side takes its half back);
- starts no request itself (**Pair**, **Pair selected** and **Pair by address** are refused) and does not complete one that was approved elsewhere;
- answers `GET /v1/pair/hello` with `403 locked` and no announcement. It stops advertising, ignores incoming discovery packets and refuses new scans or refreshes. A scan in progress stops scheduling addresses. An exchange already in flight can finish. Other servers can remember this one until the previous announcement expires.

Existing authenticated links still carry direct address updates. If both ends change address together and neither can reach the other, briefly unlock pairing on the same trusted network to allow discovery, check the links and lock again. A lock is local to one server. It does not close the TLS listener or hide the existence of the service.

Locking closes every waiting request: requests from other servers get the status `locked`, and the server's own requests are cancelled where they wait. Requests this server had already approved are left to finish. Enrolled routes are not affected.

### Closing sooner

By default the window closes after the final direct link is confirmed and no other request in that window is waiting. A partial batch keeps its remaining requests. Cancel or decline those you no longer need. A delayed completion cannot close a later window. With automatic introductions explicitly enabled, close the window by hand after checking all links or let it expire so that the additional approvals have time to finish.

The fixed deadline is enforced on use, even with the page closed and before the next housekeeping tick. The agent ordinarily tidies expired requests and records the lock within 30 seconds. On the page you can also choose to close after five minutes without a new link. The shorter timeout counts from the latest unlock, change of that setting or new peer. It can only shorten the window. The optional inactivity period remains in `pairing-autolock.json`. A longer period saved in an earlier release cannot extend the ten-minute limit. A damaged inactivity setting can be replaced from the page. It cannot open pairing.

## Introductions

When automatic introductions are enabled, after a pairing completes each participating server does the following for every other peer X it already has, with N the server it just paired with.

1. `POST /v1/peers/introduce` to X with `{peer: N, public_key: N, hostname}`.
2. If X accepted, the same call to N with X's details.
3. If one of them refuses, it tells the other with `{…, "declined": true}`. A server that had just accepted that peer from the same introducer removes it again, so a link is never left half-made.

A server accepts an introduction only if all of these hold: its `acceptIntroductions` setting is explicitly `true`; the caller is enrolled (mutual TLS); the introduced endpoint is a private literal in its own subnet; the introduced key and node ID are neither its own nor already enrolled; `sha256(public_key)` equals the fingerprint; fewer than 32 peers; and **the introduced server confirms its node ID and key itself**. For that last check the receiver connects to the introduced address, with TLS pinned to the introduced key, and reads the signed announcement on `/v1/pair/hello`: the announcement and the TLS certificate must both name the introduced node ID, and the announcement the introduced address. The introduced address must not belong to a server already linked here, and no announcement heard on the network may give that node ID with another key. A server that cannot be confirmed, for example because it is off, is not linked and nothing is recorded for its node ID; the receiver answers `409 unconfirmed`, which the introducer treats like any refusal, and the page says why. A key that is already enrolled here is not checked again. Accepted peers are stored with `introduced_by` and shown as "added via <server>".

The registry writer checks the introducer and the original enrollment window again while holding the registry lock. A request for a current link changes nothing. A known node ID or key that no longer has a link needs a new direct approval. This applies after an administrator removes a link, a peer disconnects, or a provisional introduction is withdrawn. Switching introducers or restarting the agent cannot reinstate that link.

Calls that fail because a server is unreachable are retried every 30 s for 10 minutes.

**For three servers** the default is to pair each intended link directly. To let the third link form by introduction, enable the option on all three and open enrollment on each one. Check every link under **Linked servers**.

**Limits of introductions.** They link the newcomer with the direct peers of the two servers that paired. Joining two existing clusters links each cluster with the one server from the other side, not every server with every server. **Remove** is local plus a disconnect request to that one peer; it does not spread through the cluster. Since 2026-12-08 the other linked servers can be told and offered the same removal (see [Hints and removal suggestions](#hints-and-removal-suggestions)).

## Hints and removal suggestions

**Removal on this server (D-122).** A local administrator asks for `removal-review` over the sealed desktop channel. The review covers the server ID, fingerprint, current permissions, observed local work and named recipients. A five-minute, one-use approval is required for `remove`. A changed decision or fresh pairing invalidates it. The local console can still revoke a link directly.

For the other end, a signed `POST /v1/control/disconnect-check` obtains a one-use confirmation of the current link. A signed `POST /v1/control/disconnect` must use that confirmation before it expires. The receiving server verifies its own registry again. A peer can remove only its own link. A missing answer leaves that end unconfirmed. No automatic retries or cluster-wide eviction follow.

Two helps for clusters that grew by separate pairings (D-066, OL-027). Neither adds, removes or changes a link by itself, on any server.

- **Hints.** Under **Manage → Pairing → Known to linked servers**, **Ask linked servers** sends each linked server a signed `links` control request (`POST /v1/control/links`). Each answers, signed by its root process, with the servers it is linked to: node ID, host name when known, key fingerprint and address, never the asker's own entry, at most 64. A server linked there and not here is listed with the servers that know it and the normal **Pair** button, which sends the normal pairing request with that key and address: the code is compared and approved on that server as always. Left out: this server, every key or node ID linked here, a node ID this server has on record as a signer under another key (D-041), an address that is not a private literal. A linked server that gives no list (not answering, or an older version) is named.
- **Removal suggestions.** Under **Linked servers**, the box **When I remove a link, also tell the other linked servers** (off by default) makes **Remove link** send each remaining linked server a signed `removal-notice` (`POST /v1/control/removal-notice`) naming the removed server's node ID and key. A server keeps the notice only if that server is linked there too and is not the receiver itself, at most 32 in `link-suggestions.json` in its state folder (root only), one per sender and server. Its **Linked servers** then shows "nas-a removed its link to nas-c. Remove it here too?" with **Remove link** (the normal removal, with its confirmation) and **Dismiss**. The notice and a dismissal are recorded in the Activity view; removing that server here drops the suggestion. Console, read-only: `nodecontrol-ctl suggestions`.
- **Both requests need a signature** from the sending root process, also from a server that has never signed before, so a taken-over network process cannot make one up.
- **Not built:** joining two existing groups in one step. It would need trust passed on ("B accepts Y because A says X says so"), which one wrong or taken-over server would turn into enrolment across the group.

## Address changes

A paired server whose LAN address changes does not need to be removed and paired again (D-028; since 0.9.15).

- **The moved server** checks once a minute that it still has its cluster address. If not, and one clear new address exists, it saves it, listens there and tells every paired server over mutual TLS (`POST /v1/peers/endpoint`). It also tells them at every start. Servers it cannot reach are tried again after 1, 2, 4 … up to 15 minutes.
- **The receiving server** accepts a notice only from a paired server, for that server's own entry, and only for a private address in its own subnet. It then connects to the new address itself and changes its registry only if the same key and node ID answer there. It checks at most once per 30 seconds for each paired server.
- **Announcements.** A signed LAN announcement from a paired server at another address than the registry holds starts the same check. An old announcement sent again by someone else changes nothing, because the check connects to the address and needs the server's key to answer.
- **The pairing lock** does not stop this: no server is added and no key changes.
- **The Activity view** shows "Address changed" on each server that followed.
- **Limits.** A server on 0.9.14 does not follow; remove the link and pair again there. Two servers that both change address while multicast is blocked, or a server that moves to another subnet, need pairing again.

## Console

`nodecontrol-ctl discovered servers` returns just the server list. The HTTP page uses this command and offers a link to HTTPS for pairing. Older agents may lack the list command. The page never retries with comparison data over HTTP.

`nodecontrol-ctl discovered [refresh]` and `nodecontrol-ctl pairing` include active comparison codes. Keep their output on the local console. Use `refresh` to request announcements. `nodecontrold pair list | scan | all | lock | unlock | request ADDRESS | approve ID | decline ID | cancel ID` performs the page's actions from the root console.

## Registry

Readers can inspect the saved registry concurrently. The agent waits for these reads before the final rename of a new registry. This prevents rapid local saves from exhausting the bounded checks for a replaced file. A missing replacement, a file with additional links or one accessible to other accounts still fails verification.

`peers.json` version 3 stores local inbound permissions separately from each wire peer. Each peer may carry `introduced_by` (the introducer's fingerprint) and `added` (Unix time). Versions 1 and 2 open with summary access only. The first review or registry change assigns fresh review IDs and saves version 3. Earlier binaries refuse that format. Finish every move before upgrading.

The main process assigns a fresh review ID on direct or introduced enrollment, every grant change and suspension. A local administrator must submit the matching node ID, fingerprint and current review ID together. The registry lock serializes this with pairing and revocation. Removing the link also removes its permissions. A retried introduction, address change or another peer cannot grant access. See [access after pairing](OPERATOR.md#access-after-pairing).

## Settings

Both keys are optional in the plugin's `settings.json` and are read when the agent starts. Every key of that file is listed in [SETTINGS.md](SETTINGS.md).

| Key | Default | Effect when `false` |
|---|---|---|
| `discovery` | `true` | No announcements are sent or listened for. **Scan network** and **Pair by address** still work. |
| `privsep` | `true` | `false` runs the network code in the root process again, as up to 0.9.14. For diagnosis only ([PRIVSEP.md](PRIVSEP.md)). |
| `acceptIntroductions` | `false` | No introductions are offered or accepted. Pair each link directly. |

The longer code is also off by default.

| Key | Default | Effect when `true` |
|---|---|---|
| `longPairingCode` | `false` | Every pairing with this server uses a 10-digit code instead of 6 digits ([Longer code](#longer-code)). Servers on 0.9.14 or older cannot pair with it. |

`privsepUser` (default `60931`) is the numeric user and group of the network process; change it only if another account on the server already uses that number.
