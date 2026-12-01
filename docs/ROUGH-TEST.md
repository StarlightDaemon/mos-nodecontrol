# Operating the private rough-test build

For the current graphical workflow, follow the [operator guide](OPERATOR.md). The instructions below describe the earlier 0.0.2 lab build and its console tools.


Use disposable MOS 0.6.3-stable guests on one LAN. The Proxmox servers only host those guests. NodeControl operates inside MOS. Start with two nodes and a small test workload. Use the third guest to check the application from outside the migrating node.

## Discovery and lifecycle

Install the same 0.0.2 artifact on each node. Configure a persistent private state directory and an ext4 logPool, then complete bilateral enrollment. Follow [installation](INSTALL.md) and [pairing](USAGE.md). Verify each dashboard shows live observations and the expected LXC containers, Docker containers and MOS Compose stacks. An empty array, unavailable adapter and offline peer have different meanings.

After successful read-only discovery, an administrator can unlock local write operations on the submitting and participating nodes. Enter a local MOS token with the necessary permissions through a hidden root-console prompt. Repeat after a reboot. Pairing and inventory credentials stay separate.

```bash
read -rsp 'Local MOS write token: ' nc_write
echo
printf '%s\n' "$nc_write" | nodecontrold write unlock
unset nc_write
```

On HTTPS, select a node under **Node controls**, choose **Authorize this browser**, and run its displayed public-key approval command at the console of the node serving the page. Approval lasts one hour and applies to that tab. Select a workload, perform the action and open the resulting task for progress and errors. Browser reload requires a fresh approval. The console also supports actions on HTTP-only installations.

```bash
# NODE is a peer UUID or the literal local. NAME is the local MOS workload name.
nodecontrold control "$NODE" start lxc "$NAME" "$(cat /proc/sys/kernel/random/uuid)"
nodecontrold control "$NODE" history
nodecontrold control "$NODE" detail "$TASK"
```

Use the same argument order for stop and restart and the kinds docker and compose. An identical request UUID returns the existing task on retries. For interrupted restart actions, inspect the workload before issuing a fresh request. Use `nodecontrold write forget` to lock the node. Set notifyTasks to true in its settings to send terminal operation status to the local MOS notification service. MOS applies its own provider configuration.

## Register an LXC move

Choose one workload UUID, share it between the participants, and register each local mapping **once**. Only the existing source gets adopted. Each node’s template defines its own runtime name, rootfs path, link and pinned MAC. A destination rename or MAC change belongs in that destination's profile and template. A preserved MAC keeps the DHCP identity when the network allows it.

Use a privileged, directory-backed LXC. Its rootfs and config must be on the selected pool under the runtime directory returned by `lxc-config lxc.lxcpath`. Use canonical paths. The local administrator owns the definition, template and their parent directories. State storage must permit executing a private pre-start hook. Keep templates free of secrets. Bind mounts, passthrough, custom hooks, ID maps and multiple network interfaces fall outside this adapter. Specify CPU requirements and conservative bounds for available memory, compressed bytes and logical expanded bytes, including sparse files.

On each node set the variables below to local values. On the source use its actual container config as the basis for the template. On the destination create an empty root-owned container directory and a locally approved template in the private state directory. The destination config and rootfs paths must be vacant. Inspect the template's lxc.rootfs.path, lxc.uts.name, lxc.net.0.link and lxc.net.0.hwaddr before registration. All addresses are operator-selected.

```bash
# Set STATE, WORKLOAD, PEER, NAME, IFACE and MAC on each guest.
# Set LXC_ROOT to the canonical LXC storage directory on the selected pool.
# This also accepts a bind-mounted runtime alias after checking the underlying inode.
test "$LXC_ROOT" -ef "$(lxc-config lxc.lxcpath)"
install -d -m 0700 "$STATE/templates"
# Source only, before adoption
install -m 0600 "$LXC_ROOT/$NAME/config" "$STATE/templates/$WORKLOAD.conf"
# Destination only: create "$LXC_ROOT/$NAME" and supply its approved
# config as "$STATE/templates/$WORKLOAD.conf". Keep the runtime slot empty.
nodecontrold register -kind lxc -id "$WORKLOAD" -peers "$PEER" -name "$NAME" \
  -definition "$LXC_ROOT/$NAME/config" -data "$LXC_ROOT/$NAME/rootfs" \
  -template "$STATE/templates/$WORKLOAD.conf" -network "$IFACE" -mac "$MAC" \
  -memory-mib 256 -archive-mib 512 -expanded-mib 1536
```

The example budgets suit a small fixture. Use a comma-separated list with -peers and -cpu when needed. Run the next commands only on the source. Save the task IDs and inspect their final events.

```bash
nodecontrold adopt "$WORKLOAD"
nodecontrold control local preview "$WORKLOAD" "$PEER" "$(cat /proc/sys/kernel/random/uuid)"
# After the placement task succeeds
nodecontrold control local move "$WORKLOAD" "$PEER" "$(cat /proc/sys/kernel/random/uuid)"
```

The same placement and move actions are available in the dashboard. A real move repeats placement checks. At cutover the agent disables source starts, stops the workload and moves the source data into the private transfer directory. The destination fetches the compressed archive, verifies length and SHA-256, and extracts into private staging. Source relinquishment and destination acceptance are durable before target startup. Verify application data and connectivity independently from the third node. The task's successful activation check covers native runtime state.

## Register a MOS Compose move

Use a MOS stack with its images already on both nodes. Configure a local stack on each side with the same service names, image contents, internal volume keys, mount targets and relative bind layout. Use plain self-contained YAML and a local approved template that matches the YAML MOS serves. Templates can map host paths differently on each node. Pre-register the destination stack through MOS with its execution permission absent. Its initial start should fail and the MOS stack definition should remain available. Keep the destination data directory vacant. Create the dedicated source bind-data directory even when the stack uses named volumes exclusively.

Every service must declare a read-only permission-file bind. Set the absolute source using that node's selected pool and workload UUID. The agent owns this file. The example below is a fragment to include in each service's volumes list.

```yaml
- type: bind
  source: /mnt/POOL/.mos-nodecontrol/transfers/WORKLOAD_UUID.permit
  target: /run/nodecontrol.permit
  read_only: true
  bind:
    create_host_path: false
```

Use long-form bind mappings with create_host_path false under one dedicated data directory. Standard project-owned local named volumes and named local volumes bound to mapped subdirectories are supported. A standard named volume's Docker mount point must be on the selected ext4 pool. Any pre-existing destination volume must be empty and belong to the destination project. The runtime checks for other containers sharing data. Host devices, external volumes, anonymous image volumes, privileged services, builds, Compose secrets/configs and deployment profiles require a different portability contract.

Set DEFINITION to the canonical path of the working compose.yaml under MOS Docker AppData in compose_NAME. Store a copy of that node’s approved, secret-free YAML under STATE/templates. The digest is checked against the MOS stack details API. Keep all local paths outside MOS-owned boot configuration.

```bash
nodecontrold register -kind compose -id "$WORKLOAD" -peers "$PEER" -name "$NAME" \
  -definition "$DEFINITION" -template "$STATE/templates/$WORKLOAD.yaml" \
  -data "$DATA" -network "$IFACE" -memory-mib 256 -archive-mib 512 -expanded-mib 1536
```

Adopt only on the source. Start the source stack and write a marker in each bind and named volume. Run preview and move as for LXC. Quarantine withdraws the permission file, takes the project down and verifies its containers are gone. NodeControl retains the source data and leaves the registered MOS definition in place. The destination imports data and restores its permission only after the grant. Check the markers through the application and verify a normal MOS start on the source fails.

## Maintenance, task recovery and evidence

```bash
nodecontrold control local maintenance-on "$(cat /proc/sys/kernel/random/uuid)"
nodecontrold control local evacuate "$PEER" "$(cat /proc/sys/kernel/random/uuid)"
nodecontrold control local history
nodecontrold control local detail "$TASK"
nodecontrold control local maintenance-off "$(cat /proc/sys/kernel/random/uuid)"
```

Evacuation enters maintenance, records unmanaged workloads, and moves owned profiles in UUID order to the selected destination. Each move checks placement. A failed move stops the sequence and identifies the affected workload. Maintenance remains set across agent restarts until an administrator clears it. The offline evacuation-plan command also supports comparing several candidate destinations. The execution command takes one destination per evacuation.

A queued task can be cancelled. A running cutover continues through the durable protocol. After an agent restart, unlock read and write authority on both nodes. A requeued move reads its recorded transaction and epoch. If a task has already reported failure, resolve the reported problem and submit a new move for the **same workload and destination** to reconcile the existing transfer. An uncertain lifecycle restart is marked interrupted. Source archives, retired data and transfer receipts remain on the pool for inspection. Allow space for them across repeated tests.

Record both task histories, local and remote workload state, third-node application checks and the source start refusal through MOS, native CLI and reboot. Test interruption before prepare, after relinquishment and before destination activation. Preserve both nodes' evidence before restoring snapshots. A single-node snapshot restore can replay an old owner and must remain isolated until its identity and epoch are reconciled.
