# OL-059 design note: carrying networked connections over in a move

Written 2026-12-06 by the build agent. **Design only; nothing is built.** The maintainer decided on 2026-12-06 that the first automatic mode only checks and warns about networked connections, and a workload that has one stays refused by the move, as before. This note is the starting point for the later phase.

## What "networked connection" means here

A workload that reads or writes data through the network rather than from its own folder on the pool:

- an LXC container with an `lxc.mount.entry` whose file system is `nfs`, `nfs4`, `cifs` or `smb3`, or that binds a folder of the host where MOS has mounted such a share;
- a Compose project with a named volume that uses a volume driver or `driver_opts` of type `nfs` or `cifs`, an `external` volume, or a bind mount of a host folder that is a network mount.

## What the runtime refuses today, and why

| Refused | Where | Why |
|---|---|---|
| Any `lxc.mount.entry`, `lxc.mount.fstab` | `runtime/runtime.py` `lxc_config`; `runtime/provision.py` (not a portable setting) | A mount entry names a host path or a remote share. The move archives the container's own folder only; what the entry points at is neither copied nor fenced, so after a move the workload could write to the same share from two servers, or start without its data. |
| A volume that is `external`, not `local`, or has `driver_opts` other than a bind into the data folder | `runtime/runtime.py` `compose_check`; `runtime/compose_plan.py` `project_spec` | Same reason: the data is not in the archive, and nothing stops the source's copy of the project from reaching it. |
| Nested or separately mounted folders inside the data | `runtime/runtime.py` `source_check` ("nested or independently mounted data refused") | `tar --one-file-system` would silently leave them out. |

The main rule (a workload never runs on two servers at once) is kept by fencing the source's start paths and moving the only copy of the data. A share outside the archive is outside both.

## What would have to change

1. **A typed description of each connection** in the move profile: kind (NFS or SMB), server address, export or share name, mount options from a closed list, and the mount point inside the workload. No free-form option strings, no credentials in the profile.
2. **Destination check:** the destination must have the same share mounted (or able to be mounted) with the same identity. Comparing addresses is not enough: the check should read a marker file the plugin writes on the share at preparation, through the destination's own mount.
3. **Fencing that covers the share:** while the workload moves, the source must not be able to start it. The start gate already covers that for the workload itself; a second check (the marker file names the current owner and epoch) would let a workload on either server refuse to start if the share says another server owns it. This is the part that needs the most care: it adds a second place where ownership is written.
4. **Relaxed runtime checks, narrowly:** `lxc_config` and `compose_check` would accept exactly the connections the profile describes and nothing else; the archive still excludes them, and the plan says so.
5. **Credentials:** SMB shares usually need a user and password. MOS keeps them in its own settings. The plugin must not copy them between servers; the operator sets up the share on the destination in MOS, and the plugin only checks it is there.

## Facts needed from a MOS server first

- How MOS mounts remote shares (its own "remote shares" feature?): where the mount points are, which options, whether they come back after a reboot before workloads start.
- Whether MOS's LXC page writes `lxc.mount.entry` for shares itself, and in which form.
- Whether MOS's Docker page creates NFS or SMB volumes through `driver_opts` or binds host mount points.
- Whether any MOS service acts as uid 500 on shares (same unknown as in OL-061).

## Risks

- **Two writers through a share.** The biggest risk: the share is reachable from both servers at all times. Only a marker with owner and epoch, checked before every start, closes it; without that, carrying shares over would weaken the main rule. Recommendation: do not build this phase without that check.
- **A share that is down during the move**: the destination check fails, and the move must stop before the source is fenced, as every other destination check does.
- **Different mount options** (read-only on one server, other user mapping): the check compares a closed list of options and refuses any difference.
- **Credentials leaking into a task record or the activity view**: never store them; record only the share's address and name.

## Proposed order

1. Read the facts above on a MOS server (one lab round).
2. Design the marker and the start check, with a security review, in the same style as D-041 and D-044.
3. Build for LXC NFS first, then SMB, then Compose volumes.
