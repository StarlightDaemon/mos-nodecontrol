# F-11 Witness device: design note (D-075)

Written 2026-12-08 by the FEATURES build agent. **Not built, by plan.** This note records why, and what a later design would need, so the idea is not reopened by accident.

## What a witness is

A small always-on machine (a Raspberry Pi, a VM elsewhere) that runs no workloads and only votes, so a group of two servers has three votes and the side that still reaches the witness can tell it holds the majority (D-024 §5).

## Why it is not built

- **Votes decide only automatic failover.** A majority matters when software, with nobody present, decides that a lost server's workloads may start elsewhere. MOS NodeControl does not do that: D-024 and the main rule (a workload never runs on two servers at once) rule out automatic failover. Every move is started by an administrator, and recovery after a lost server is always started and confirmed by an administrator.
- **Without failover a witness decides nothing.** Moves need both servers to answer (the source fences before the destination starts). A third machine cannot replace an answer from the source, and an administrator who confirms a recovery already states what a witness would vote on: that the other server is gone.
- **It would add a machine to keep, secure and update** (its own key, pairing, MOS NodeControl build for a non-MOS host) for no change in behaviour.
- **Standby copies are not built either** (D-072), so there is no recovery for a witness to support.

## What a later design would need

Only if automatic failover is ever decided on, against D-024:

1. **A vote-only agent:** pairs like a server, holds a key, keeps no workloads, answers a single signed "who do you see" question; runs on a non-MOS Linux host, so it needs its own packaging and update path.
2. **Fencing that does not rely on the lost server's cooperation:** a server that loses the majority must stop its workloads by itself within a known time, and the side that gains it must wait longer than that before starting anything. That needs a start gate MOS itself provides for Docker (see D-072 and the platform review's question Q3) and a hardware or power fence for a server that hangs.
3. **Quorum loss behaviour:** what each server does when it sees neither the other server nor the witness (stop everything, or keep running and never start), and how an administrator overrides it on purpose.
4. **Epochs and records:** the takeover record and authority epochs of the move (`internal/migration`) extended to a vote, so a returning server learns it lost and keeps its copy fenced.
5. **Tests on three real machines** with cut network links in every combination.

Until automatic failover is chosen, the witness stays out.
