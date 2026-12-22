# Moving more workloads between MOS servers

The goal is one choice of workload and destination, one review of a move and one resumable task. An eligible running VM requires live migration. Offline moves disclose downtime and preserve stopped state unless the operator requests a start. No loss of contact gives another server permission to start a copy.

## What the operator can use

| Workload | Current scope | Next proof |
|---|---|---|
| Directory-backed LXC | Automatic preparation, destination folder and configuration, copy and start | Check the MAC and address independently. Test restoration of backups from before and after installation of the start hook. |
| Supported Compose project | Recreate the project and local volumes, map bind data into a workload-specific directory, return it to the saved path on a reverse move | Repeat the mixed storage checks after upgrades. Verify independent mounts, multi-server direct returns and reachability from outside the service. |
| Standalone Docker | Start, stop, restart, evacuation exclusions and a [local source comparison](../OPERATOR.md#check-a-standalone-docker-container) | Verify reproducible settings, storage identity and destination dependencies. Establish a durable start check before allowing transfers. |
| Virtual machine | Compare selected VM requirements locally and report exclusions during evacuation | Verify native exclusion across every start path, disk protection, offline handover and running migration. |

On MOS the first move found a dedicated folder, a mixed project brought back new data on both mounts, and the sibling stayed unchanged. A stopped container sharing the folder blocked a separate plan. Evacuation previews matched native inventory in both directions. A full mixed evacuation and independent reachability checks remain open.

## Storage and recovery contract

1. Discover every persistent object from the runtime and compare it with the definition MOS will recreate. Report unclassified writes, outside consumers and missing mounts. Never infer that a common parent is dedicated to a project.
2. Show the source object, target pool, new directory or volume, data size, temporary space, existing data conflicts, network dependencies and downtime. A proposed mapping must survive a second check on both servers before either runtime changes.
3. Create only missing workload objects inside an existing selected and mounted pool. Keep unrelated data and server-specific settings in place. Never format disks, create a pool, follow a link out of the approved tree or silently reuse a same-name object. A retry can reuse only a matching record for the same workload and transfer.
4. Stage a stopped destination, fence the source, transfer and verify contents and metadata, then hand over ownership durably before permitting a destination start. A retry after handover must resume at the destination. Never start the source based on a timeout. Keep retained data for explicit cleanup.
5. Test an outward move, return and onward move, changed source definition after planning, missing and full storage, disconnection and reboot at each transition. Observe both native runtimes and the ownership records. A duplicate start or a failed start check stops testing.

## What each new adapter needs

**Standalone Docker.** Start with one container using a locally available image pinned by digest and dedicated persistent storage. Compare the MOS template, Docker inspection and writable layer. Refuse an unaccounted writable layer, anonymous volumes, external volume drivers, shared namespaces, host devices or dependencies the destination cannot reproduce. Avoid including environment contents in plans or logs. Test MOS recreation, direct Docker start, daemon restart policies and the watchdog after reboot. A retained source must remain unable to start by any of those routes. See [the standby design](F-02-standby-design-note.md) for the separate problem of recovering an unreachable owner.

**Virtual machines.** Begin with a stopped guest, a single local disk and a mapped network. Verify inactive and active definitions, UUID, CPU and machine type, firmware, MAC, disk format, virtual size, backing chain, snapshots, saved state, NVRAM and TPM state. Reject any resource the adapter cannot preserve. A missing detail stays unknown. Prove that MOS, libvirt, autostart and restore cannot start an old copy after handover. Verify guest data and identity from inside the new owner. VM import, start and migration stay disabled until those checks hold.

**Live VM acceptance.** Verify compatible CPU, machine, devices, storage and network on both ends. Keep guest memory, a client session and disk writes continuous. An uncertain handoff must block an independent start. Exercise cancellation before cutover and lost acknowledgements afterwards. A running VM must never silently become a cold move.

**Destination setup.** A move may suggest separate host preparation tasks. Each missing bridge, VLAN or pool needs its own resource checks, impact review and approval by an administrator of the destination. Preserve the management path, validate rollback and verify the result. The existing move cannot authorize any host change. Plan the transfer again after preparation.

**Evacuation.** An exclusion is a reason to inspect the source before maintenance. A completed evacuation covers only eligible transfers. The VM list is a point-in-time observation and cannot establish that a host is safe to power down.
