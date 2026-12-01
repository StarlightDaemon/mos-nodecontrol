# Troubleshooting

| Observation | What to check |
|---|---|
| Agent stopped after boot | Check the reported MOS release, version folder name, package architecture and boot hook output. Use the strict local status command to distinguish an unreachable socket from a degraded agent. |
| Local console works but the page cannot reach the agent | Check the MOS query response and runner identity. The Unix socket is restricted. Preserve the error message without session headers or cookies. |
| Pool unavailable | Compare the configured pool name to the actual mount point. A directory under /mnt alone cannot establish that a pool is mounted. |
| Identity damaged or changed | Stop enrollment. Compare the public fingerprint against the operator's record. Recover the existing identity using the operator's recovery process. A replacement requires explicit revocation and fresh approvals. |
| Enrollment rejected | Check the fingerprint on the peer itself, the recipient, both clocks and storage permissions. Generate a fresh invitation after expiration. |
| Paired node offline | Compare the configured address and port with the signed invitation, confirm reciprocal approval and agent startup, and check the last-seen time before acting on cached data. |
| Workload controls absent | The current development build implements read-only node discovery. Workload transitions require later acceptance milestones. |
