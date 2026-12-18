# Notifications when nobody is watching

A server can send a MOS notification when a paired server stops answering or answers again, or when one of its own readings stays past a limit. Built on 2026-12-05 (F-01, decision D-030). In 0.9.15; not yet seen working on a real MOS server.

**Everything is off until an administrator turns it on.** A server with nothing turned on runs no timer and sends nothing between servers that it did not send before.

## What can be watched

| What | Setting | Notice when | Ends when |
|---|---|---|---|
| A paired server stops answering | "Tell me when a paired server stops answering or answers again" | 3 checks in a row got no answer (about 3 minutes) | 2 checks in a row got an answer |
| A pool fills up | a limit from 50 to 99 % | the fullest pool is at or over the limit for 5 minutes | 2 checks in a row under the limit |
| The CPU runs hot | a limit from 40 to 110 °C | at or over the limit for 5 minutes | 2 checks in a row under the limit |
| Memory is nearly used up | a limit from 50 to 99 % | at or over the limit for 10 minutes | 2 checks in a row under the limit |
| The selected pool is not mounted | on or off | missing for 2 minutes | 2 checks in a row with the pool mounted |
| A pool's parity is stale | a number of days from 1 to 90 (`parity_days`) | a pool with SnapRAID parity has had no successful sync for that long | 2 checks in a row with a recent successful sync |
| A pool will soon be full | on or off (`forecast`) | the forecast says the pool is full within 14 days | 2 checks in a row without that forecast |

**Storage notices (D-063).** Both read the Storage health report, which MOS's files feed every 30 minutes; they are off by default and left out of `alerts.json` while off. MOS already sends its own notices about disk health and about a SnapRAID run that fails, so these add only what MOS does not watch. No sync known yet (MOS keeps its SnapRAID logs in RAM, so none after a reboot until the plugin's own record has one) and an operation that is running raise nothing. The forecast needs a week of readings on a pool that holds plugin storage.

**What "full" means for a pool.** The same percentage the page shows: space in use out of the space that can be used, as `df` prints it. Space the filesystem keeps back for the system (5 % on ext4 by default) counts on neither side, so 100 % is the point where the next write fails. Up to 0.9.15 that reserve was counted as used; on such a filesystem a limit set then is now reached slightly later (with a 5 % reserve and a limit of 90 %: when 9.5 % of the pool's size is still available instead of 10 %), and means "this share of the usable space is gone" (D-038). While the pools are not read yet just after a boot there is no figure, and nothing is raised or ended.

A reading that cannot be taken (for example a machine without a temperature sensor) raises nothing. The time windows are fixed; only the limits are settings.

**Priorities.** MOS's notifier passes `normal`, `warning` and `alert` on to e-mail and push providers unless you chose other levels in MOS's notification settings. MOS NodeControl uses `warning` when an alert starts (a server not answering, a pool filling up, a CPU or memory limit, the pool missing, a storage notice), `normal` when it ends and for the test notification and finished tasks, and `alert` for a failed task. Before HARDENING H5 a failed task was sent as `high`, which MOS shows on its page but does not pass on by default.

**Task results.** "Tell me when a task on this server finishes or fails" sends one notice for every task that ends on this server (a start, stop, restart, move, evacuation or recovery): "succeeded" with normal priority, "failed" with alert priority, each with the task's number. A move that stopped part-way and only needs **Resume interrupted move** is sent as "failed" too; the page's Tasks list shows it as "Stopped – needs Resume" (D-092). It is the same notice the older `notifyTasks` key of the settings file turns on; either one is enough, and the key keeps working. It starts no check between servers and has no cool-down: one task, one notice.

## Where to set it

**Manage → Notifications** on each server. The settings are per server: turn the offline notice on on every server that should take part. **Send test notification** sends one notice through MOS at once and writes a line to the Activity view, so you can see whether MOS delivers it.

The settings are kept in `alerts.json` in the agent's state folder on the selected pool. If that file is damaged, everything is off and the section says so until the settings are saved again. If the pool mounts after the agent started, the settings are read again as soon as the agent can use its state folder, so they apply without a restart. Console, read-only: `nodecontrol-ctl alerts`.

## The check between servers

While the offline notice is on, a server asks each paired server once a minute for `GET /v1/ping`, over the existing paired link (mutual TLS, enrolled keys only, same port). The answer is the node ID and whether that server has the offline notice turned on. Nothing else travels, nothing can be changed through it, and a server that is not paired is refused.

A server on 0.9.14 or older does not know `/v1/ping`. It is asked for `/v1/node` instead, which it has always answered, and tried again with `/v1/ping` once an hour in case it was updated. Such a server can be watched, but does not watch.

This is the one place where servers talk to each other without a page being open (an exception to D-021). Measured in a test with three servers on one machine: one round is 2 connections and about 8.4 KB in total (4.2 KB sent, 4.1 KB received) per watching server per minute. With the notice off there is no round at all.

## Only one notice

When a server goes away, every other server notices. To send one notice and not one per server, the servers that have the offline notice on agree without talking about it: the one with the lowest node ID among those that still answer each other sends it. The server that went away is never counted. If the chosen server is gone too, the next one takes over after 5 minutes.

The sender choice on each server can override this:

- **Automatic**: the rule above.
- **Always this server**: sends, whatever the others do. Two servers set this way send two notices.
- **Never this server**: never sends notices about other servers. If every server says never, nobody is told.

Limits on a server's own readings are always that server's own business: it sends those notices itself.

If the network splits so that servers on both sides are running but cannot reach each other, each side sends its own notice about the other. That is correct: each side really cannot reach the other.

## Not too many

The same thing is announced at most once an hour. If a server goes offline, comes back and goes offline again within the hour, the second time is written to the Activity view but not sent as a notification. There are no repeats while something stays wrong: one notice when it starts, one when it ends. The "ended" notice is sent only when the "started" notice was.

## The record

Every alert that starts or ends is written to the Activity view of the server that sends it ("nas-b is not answering", "Pool space is running low", "Test notification sent"), even when MOS did not take the notification.

A change of the notification settings is recorded too: "Notification settings changed", by the administrator, with every setting as it is after the change (for example "paired servers on, sender auto, pool limit 90 %, CPU limit off, memory limit off, pool not mounted off, task results on"). Saving without changing anything records nothing. Task notices are not written to this record a second time: every task already has its own entry.

## Limits to know

- **Delivery depends on MOS.** The agent hands the notice to MOS's local notification socket and waits one second. Whether MOS 0.6.3 or 0.6.4 shows and forwards it has not been observed (OL-025). Use **Send test notification**.
- **A notice says what one server saw.** "Not answering" means not reachable over the paired link from the sender: the server may be off, its agent stopped, or the network between them broken.
- **With the network process taken over** (see [PRIVSEP.md](PRIVSEP.md)), an attacker could make a paired server look offline or online to this server, so a false notice or a missing one is possible. No workload, fence or record is affected: alerts only ever send notifications.
- **A paired server that is already down when the agent starts** (or when the offline notice is turned on) is announced like any other, after 3 checks without an answer: about 3 minutes after the agent starts (the first check runs one minute after start). That is what tells you about a server that stayed off after a power cut. The other side of it: a server that needs longer than that to answer after a shared restart gives an "is not answering" notice and, soon after, an "is answering again" notice. To avoid that, choose **After this server starts, wait 10 minutes before calling a linked server offline** (off by default; D-061): a linked server that has not answered since this server started, or since the offline notice was turned on, is then called offline only after 10 minutes without an answer, and the notice says how many checks it missed. A server that answered and then stops is still called offline after 3 checks. The choice is saved as `grace` in `alerts.json` only while it is on.
- **Removing a pairing** ends any alert about that server silently.
