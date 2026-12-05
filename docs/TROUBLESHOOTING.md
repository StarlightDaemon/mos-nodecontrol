# Troubleshooting

| Observation | What to check |
|---|---|
| Agent stopped after boot | Check the reported MOS release, version folder name, package architecture and boot hook output. Use the strict local status command to distinguish an unreachable socket from a degraded agent. |
| Local console works but the page cannot reach the agent | Check the MOS query response and runner identity. The Unix socket is restricted. Preserve the error message without session headers or cookies. |
| Pool unavailable | Compare the configured pool name to the actual mount point. A directory under /mnt alone cannot establish that a pool is mounted. |
| Identity damaged or changed | Stop enrollment. Compare the public fingerprint against the operator's record. Recover the existing identity using the operator's recovery process. A replacement requires explicit revocation and fresh approvals. |
| No cluster address | The server found no single LAN address to use. Connect it to the network, or choose the address under **Change address** when it has several. Docker and LXC bridge addresses are never offered. |
| A server is missing under Servers on this network | Both servers need MOS NodeControl 0.9.9 or later, a cluster address in the same LAN, and `discovery` not set to `false`. Choose **Refresh servers**, then **Scan network** (some switches and virtual bridges drop multicast). If the scan finds it, pairing works normally. If not, use **Pair by address**; if that also fails, port 9443 between the two servers is blocked. `nodecontrol-ctl discovered` shows what the agent hears. |
| Pair fails with "couldn't reach" | The other server is off, runs a version before 0.9.9, has no cluster address yet, or port 9443 is blocked between them. Open MOS NodeControl on the other server and compare its Cluster address. |
| The codes differ | Each server has its own code: compare with the line for **that** server on the page where you chose Pair all. If that line differs, choose **Decline**. Something between the two servers answered in place of one of them, or the request came from a different server than you think. Pair again; if the codes differ again, check the network before trusting it. |
| "Pairing is locked" | The server named in the message refuses new servers. Open MOS NodeControl on it and choose **Unlock pairing**, pair, then choose **Lock pairing** again. No Pair buttons on a page means that page's own server is locked. |
| A pairing request disappeared without Approve | The two servers were linked another way in the meantime, usually through an introduction after you approved on another server. The page says "already linked". Nothing more is needed. |
| Key changed | Two different identities announced the same node ID, for example after a restored or cloned boot disk. Pairing with either is blocked until only one is announcing (about two minutes after the other stops). |
| Clock differs | Set the date and time on both servers (within 10 minutes of each other), then choose **Refresh servers**. |
| Request expired | A pairing request lasts 10 minutes. Choose **Pair** again. |
| One-sided pairing | The other server approved but this one never finished (it was switched off or lost the network). Remove the server under Paired nodes on the side that lists it, then pair again. |
| A server did not join the others | A server with `acceptIntroductions` set to `false` refuses introductions; both pages say so. Pair those two servers directly. Joining two existing groups links each group only with the one server from the other side; pair the remaining ones directly. |
| Paired node offline | Compare the configured address and port with the signed invitation, confirm reciprocal approval and agent startup, and check the last-seen time before acting on cached data. |
| Workload controls absent | Check the selected node, complete discovery and unlock write access on the submitting and receiving nodes. HTTPS and a console-approved tab key enable dashboard writes. |
| Task interrupted during restart | Inspect the runtime and audit before retrying a lifecycle action. A move resumes from the durable epoch after unlock. |
| Prepare or activation failed | Keep both nodes and their persistent pools intact. Restore the reported prerequisite and reissue a move for the same workload and destination. A source that has relinquished stays fenced. |
| No MOS NodeControl card on the MOS Dashboard | Check the Dashboard's own setting for hidden cards first. If the card is not offered there, this MOS version may not show plugin cards; the plugin page under **Plugins → MOS NodeControl** works without it. Please report the MOS version. |
| A server shows **Update needed** | It runs MOS NodeControl before 0.9.12. Update it there; the note clears within a minute. |
| A server shows **Offline** on the Cluster view but is running | Open MOS NodeControl on that server and check that it is Healthy and still paired with this one (**Manage → Paired nodes**). An address change after pairing needs the link removed and paired again. |
| Charts are empty or short | History is kept in memory and starts when MOS NodeControl starts. The 1-hour chart fills within seconds; the 24-hour chart gains one point a minute. |
| CPU temperature shows a dash | The server exposes no CPU sensor the plugin knows (AMD `k10temp` or `zenpower`, Intel `coretemp`, or the package thermal zone). Common in virtual machines. |
