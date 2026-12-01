# Troubleshooting

| Observation | What to check |
|---|---|
| Agent stopped after boot | Check the reported MOS release, version folder name, package architecture and boot hook output. Use the strict local status command to distinguish an unreachable socket from a degraded agent. |
| Local console works but the page cannot reach the agent | Check the MOS query response and runner identity. The Unix socket is restricted. Preserve the error message without session headers or cookies. |
| Pool unavailable | Compare the configured pool name to the actual mount point. A directory under /mnt alone cannot establish that a pool is mounted. |
| Identity damaged or changed | Stop enrollment. Compare the public fingerprint against the operator's record. Recover the existing identity using the operator's recovery process. A replacement requires explicit revocation and fresh approvals. |
| Enrollment rejected | Open both MOS pages over HTTPS and connect their sessions. Confirm that both nodes have a cluster address, the clocks agree and Firefox allows the peer window. Choose Add node again and approve the requesting MOS address in the other window. |
| Paired node offline | Compare the configured address and port with the signed invitation, confirm reciprocal approval and agent startup, and check the last-seen time before acting on cached data. |
| Workload controls absent | Check the selected node, complete discovery and unlock write access on the submitting and receiving nodes. HTTPS and a console-approved tab key enable dashboard writes. |
| Task interrupted during restart | Inspect the runtime and audit before retrying a lifecycle action. A move resumes from the durable epoch after unlock. |
| Prepare or activation failed | Keep both nodes and their persistent pools intact. Restore the reported prerequisite and reissue a move for the same workload and destination. A source that has relinquished stays fenced. |
