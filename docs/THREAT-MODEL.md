# Threat model

Protected assets include node identity, local MOS credentials, workload data, authority epochs and the audit trail. The trust boundary crosses the browser, MOS query runner, Unix socket, privileged helper, peer transport and archive importer. Administrators with unrestricted root access can modify disks or bypass a hook. Whole-node rollback or cloning can replay an old identity and epoch and requires isolation and reconciliation before reconnecting.

| Failure or attacker | Required control | Acceptance test |
|---|---|---|
| Unauthorized MOS user or local process invokes an action | Verify administrator rights server-side, restrict socket and helper caller identity, allow typed operations only | Run queries as each MOS role. A hidden page alone cannot satisfy this check. |
| LAN impersonation or reused invitation | Pin identity after bilateral confirmation, expire and consume invitations, require mutual TLS and check revocation | Try incorrect fingerprints, repeated invitations, expired certificates and revocation during an active session. |
| A paired node requests a broader action | Authorize every verb and workload locally, check ownership and version, keep MOS credentials local | A peer cannot select arbitrary commands, files, API paths or a third node. |
| Transfer input writes outside staging or exhausts a pool | Constrain path resolution, validate link targets, cap decoded bytes and inode counts, reject unsupported hooks, devices and mounts | Reject malformed manifests and archives, enforce quotas and leave source recoverable. |
| Crash, lost response or competing commands creates two owners | Durable grant before send, durable acceptance before start, workload lock and discovery-path quarantine | Reboot, retry and reorder messages at each transition. Exercise all normal start paths and uninstall. |
| Boot media exposes the node key or secrets leak into logs | Require enforceable key permissions before enrollment, redact logs and record public fingerprints only | Inspect file mode and public outputs. Deny enrollment on unsafe storage. |
| Stale inventory or unavailable storage misdirects an evacuation | Show observation time, refresh before mutation, refuse when pool identity or capacity is uncertain | Remove the pool during preflight and change destination state between planning and execution. |

The current foundation exposes local health. Federation controls above require implementation and MOS evidence before enabling remote operations.
