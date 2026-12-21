# MOS NodeControl product definition

An administrator can open MOS NodeControl on an enrolled MOS server to manage workloads across the federation. Each workload has one execution owner. An unreachable owner keeps its authority. These flows describe the 1.0 target. See [Compatibility](COMPATIBILITY.md) for the capabilities verified so far.

| Operator flow | Proxmox counterpart | Result visible to the operator |
|---|---|---|
| Inspect the federation | Datacenter summary and node list | Each node shows freshness, MOS version, CPU, memory and usable pool space. An offline node retains its last observation and timestamp. |
| Join or remove a peer | Cluster join | Open pairing briefly on both servers, select the intended peer, compare codes and approve the link. Introductions require opt-in. Review permitted actions independently and revoke access on the granting server. |
| Find a guest | Cross-node guest list | Filter by node, kind, name and state. Identical names on different nodes remain distinct. |
| Control a guest | Start, stop, restart | Confirm the target and action, receive a task ID immediately, and inspect progress or the reason for refusal. |
| Inspect work | Task log | History shows who requested an operation, which node executed it, the workload UUID and the terminal outcome. |
| Move an LXC container | Offline migration | Choose destination pool, name and identity policy. Review conflicts and downtime before stopping the source. Verify destination health from a third node. The operator explicitly disposes of the retained, fenced source. |
| Move an application | Docker portability | Review the compose project, pinned images, named volumes, destination bind mappings and restart policy as a unit. Verify data and service health before accepting the move. |
| Prepare a destination | Network and storage setup | Map existing objects by identity. Review missing resources and separately approve host changes on the destination before a new transfer review. |
| Move a virtual machine | Live or offline migration | Keep a compatible running guest online and preserve stopped state for a stopped guest. Report blockers without silent fallback. Prove both ownership and application state before cleanup. |
| Drain a node | Maintenance and evacuation | Review eligible guests, capacity and exclusions. Enter maintenance, move sequentially, and stop on an uncertain result. Report each completed, failed and skipped operation through the UI and MOS notifications. |

MOS must check administrator authorization for every command the page can issue. The dashboard reports an unavailable dependency or stale observation explicitly. Each mutation revalidates current state at the owning node.
