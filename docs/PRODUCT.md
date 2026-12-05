# MOS NodeControl product definition

An administrator can open the plugin on any enrolled MOS server to manage workloads across the federation. Each workload has one execution owner. An unreachable owner keeps its authority. The first deliverable, 0.0.1, shows the local agent's identity and health. The remaining flows below describe the release target.

| Operator flow | Proxmox counterpart | Result visible to the operator |
|---|---|---|
| Inspect the federation | Datacenter summary and node list | Each node shows freshness, MOS version, CPU, memory and usable pool space. An offline node retains its last observation and timestamp. |
| Join or remove a peer | Cluster join | Servers on the same LAN list each other by themselves. The administrator chooses Pair next to a server, then approves the request on that server after comparing a six-digit code. A server already in a cluster introduces the newcomer to its other peers, unless a server has introductions turned off. Revocation removes access on the revoking node. |
| Find a guest | Cross-node guest list | Filter by node, kind, name and state. Identical names on different nodes remain distinct. |
| Control a guest | Start, stop, restart | Confirm the target and action, receive a task ID immediately, and inspect progress or the reason for refusal. |
| Inspect work | Task log | History shows who requested an operation, which node executed it, the workload UUID and the terminal outcome. |
| Move an LXC container | Offline migration | Choose destination pool, name and identity policy. Review conflicts and downtime before stopping the source. Verify destination health from a third node. The operator explicitly disposes of the retained, fenced source. |
| Move an application | Docker portability | Review the compose project, pinned images, named volumes, destination bind mappings and restart policy as a unit. Verify data and service health before accepting the move. |
| Drain a node | Maintenance and evacuation | Review eligible guests, capacity and exclusions. Enter maintenance, move sequentially, and stop on an uncertain result. Report each completed, failed and skipped operation through the UI and MOS notifications. |

MOS must check administrator authorization for every command the page can issue. The dashboard reports an unavailable dependency or stale observation explicitly. Each mutation revalidates current state at the owning node.
