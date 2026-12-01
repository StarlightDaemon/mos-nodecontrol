# Release roadmap

Versions advance after local checks and the milestone's MOS evidence are recorded. The foundation is under acceptance. Later rows describe planned work.

| Version | Deliverable | Acceptance evidence |
|---|---|---|
| 0.0.1 | Installation, identity, health and detached boot | Local package checks and the foundation checklist in TESTING.md. Capture real query output, boot ordering, state permissions, uninstall and reinstall. Resolve the six installer questions. |
| 0.0.2 | Enrollment, pinned mutual TLS, read-only inventory and node dashboard | Three pairwise enrollments. Each dashboard shows all workloads and freshness. Expired, mismatched and revoked peers cannot connect. |
| 0.0.3 | Typed remote lifecycle, durable task polling and audit | Perform every supported operation from each node. Retry an interrupted request and restart the agent. One task and one outcome per request. |
| 0.0.4 | Export, resumable transfer and stopped import | L09–L14 compare native and raw archive metadata, alternate names and pools. Document the selected format. |
| 0.0.5 | Journal, authority handoff, quarantine and reconciliation | L17–L26. Inject restart, space, digest and transport failures. Attempt WebUI, API, CLI and boot starts before and after grant. |
| 0.1.0 | LXC migration wizard | L15–L16 plus all exclusivity checks. Verify identity preservation and rename, application reachability from a third node and operator acceptance. |
| 0.2.0 | Compose project migration | On two nodes verify named volumes, mapped binds, content, service health and exclusive execution across restarts. |
| 0.3.0 | Maintenance and evacuation | Evacuate one node sequentially, verify exclusions, stop on a failed move and inspect the report and notification. |
| 0.4.0 | Hardening and lifecycle compatibility | L27–L31 cover offline boot, late pool, interrupted update, OS upgrade, rotation and revocation. Exercise helper authorization and crash recovery. |
| 1.0.0 | Release candidate and operator documentation | Confirm all product flows, hosted CI, two identical builds, three-node acceptance, Hub lifecycle and release asset inventory. Publication requires the maintainer. |

A single observed double start blocks every migration release. A missing observation leaves the corresponding criterion open. CI, simulations and MOS evidence each need their own recorded result.

Future candidates include VM adapters, cross-subnet transports and incremental replication on btrfs or ZFS. Automatic failover, consensus, live migration and hardware passthrough are outside the 1.0 series.
