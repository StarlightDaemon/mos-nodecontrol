# F-02 Standby copies and "Recover here": design note (D-072)

Written 2026-12-08 by the FEATURES build agent. **Not built.** This note says why, and what a later design would need, so the question is not reopened by accident.

## The rule this feature would have to keep

A workload never runs on two servers at once. A standby copy is only safe if, after an administrator chose **Recover here** on the holder, the original server can never start its copy again by itself, including after a power cut, with no administrator present and no linked server answering.

## What the design would have been

- Cold copies of chosen workloads on a schedule the source administrator sets (a short stop on the source, the move's guarantees), imported fenced on one holder, marked as a standby, with no authority epoch.
- A permanent start gate on the source for every workload with a standby: a start is allowed only after the holder has answered "no recovery happened", or a local administrator overrides it.
- **Recover here** on the holder only, showing the copy's age and when the source was last seen, after a typed confirmation that the source is powered off or disconnected; it writes a durable takeover record with the next epoch. A returning source that learns of it keeps its copy fenced, as a retained copy.
- No automatic failover (D-024).

## Why it is not built: one start path the gate cannot cover

The plan allowed this item only if the boot-time gate could be made sound against MOS's own start paths. It can for LXC, and it cannot for Docker.

| Start path | Gate today | With a standby |
|---|---|---|
| LXC autostart at boot, and any start from MOS | The private pre-start hook (D-045, `docs/ARCHITECTURE.md`) runs before every start and asks the ownership record. | Could ask the holder first, and refuse when the agent or the holder does not answer. Sound, at the cost of no autostart while the holder is away. |
| A Compose project started from MOS | The mandatory read-only permission-file bind: a missing file makes Docker refuse to create or start the container. | Sound for starts that go through MOS NodeControl's own decision. |
| **Docker's own restart policies** (`restart: always` / `unless-stopped`) **when the Docker daemon starts after an unclean shutdown** | The permission file is still there: the server lost power while the workload ran, so nothing removed it. Docker restarts the container as soon as the daemon is up, before MOS starts plugins and before the agent can ask anyone. | **Not covered.** |
| The MOS Docker watchdog starting or rebuilding child containers of a parent network container (references/upstream/full/mos-docker-watchdog, README "Container Dependency Handling") | Same as above. | Not covered while the permission file exists. |

The only way to close the Docker path with the permission file would be to delete the file right after each start (the running container keeps its bind), so that the file is absent at every boot. That breaks ordinary operation: every crash restart by the restart policy, every restart from MOS's own Docker page and every watchdog rebuild would fail until the agent puts the file back, and the agent cannot see those starts coming. A workload with a standby would be less available than one without, which defeats the feature.

The other ways all change MOS itself or the user's projects (rewriting restart policies to `no`, a Docker authorization plugin, starting the Docker daemon after the agent), which this plugin does not do: it builds against MOS's own interfaces.

## What a later design would need

1. A start gate that Docker itself consults at daemon start, provided by MOS (for example a supported hook before the daemon restarts containers, or MOS starting containers itself instead of Docker's restart policies), confirmed on a server.
2. The order of the boot on MOS: when the Docker daemon starts, when LXC autostart runs, when plugins start (not documented; OL-002 and the lab notes cover only parts).
3. A takeover record that survives on the holder and is checked by the source before any start, with the epoch rules of the move (`internal/migration`).
4. A clear answer for "the holder is gone too": the source must then stay stopped until a local administrator overrides, and the page must say so.
5. Copy scheduling and storage limits on the holder, reusing the move's archive and staging checks.

Until 1 and 2 exist, standby copies stay out. Moving a workload ahead of planned downtime (moves and evacuation) remains the supported way.
