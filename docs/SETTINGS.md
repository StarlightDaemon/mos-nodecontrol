# Settings file reference

MOS NodeControl reads one optional settings file when its agent starts:

`/boot/optional/plugins/nodecontrol/settings.json`

Most servers never need to edit it. Everything an administrator normally changes (the pool, pairing, notifications) is set on the plugin's page and kept elsewhere.

## Rules

- **Every key is optional.** A missing file, an empty object `{}` and a file with only some keys all work; a key that is absent has the default in the table. This matters because MOS copies `settings.json` only when the plugin is first installed, never on an update: a key added in a later release is absent on every server installed before it.
- **A key the agent does not know is ignored.** A file written for a newer release still loads on an older one.
- **A file that is not valid JSON, or a value outside its range, stops the agent with a message.** It does not fall back to defaults, so that a typing mistake cannot quietly move the server's identity somewhere else.
- **Changes take effect when the agent restarts** (restart the plugin, or reboot).
- The file holds no secrets.

## Keys

| Key | Type | Default when absent | Meaning |
|---|---|---|---|
| `stateDir` | text | `/boot/optional/mos-nodecontrol` | Full path of the folder that holds the server's identity. An empty text counts as absent. Never a folder inside `/boot/config`. Choosing a pool on the page is the normal way; see [INSTALL.md](INSTALL.md). |
| `logPool` | text | none | Name of a mounted pool for the task journal and log files. Empty: no pool chosen. |
| `peerListen` | text | chosen automatically | Address and port the agent listens on for paired servers, for a server with more than one network. See [CONSOLE-REFERENCE.md](CONSOLE-REFERENCE.md). |
| `mosAPIBase` | text | `http://127.0.0.1/api/v1` | Where the agent reaches the local MOS API. An empty text counts as absent. |
| `notifyTasks` | true/false | `false` | `true`: a MOS notification when a task (a move, a restart) finishes or fails. The same can be turned on in **Manage → Notifications**; either is enough. See [ALERTS.md](ALERTS.md). |
| `discovery` | true/false | `true` | `false`: no announcements are sent or listened for on the local network; **Scan network** and **Pair by address** still work. See [PAIRING.md](PAIRING.md#settings). |
| `acceptIntroductions` | true/false | `false` | If explicitly enabled, a server can introduce its trusted peers to each other and accept new links from trusted peers while pairing is open. Existing links stay in place. See [pairing](PAIRING.md#introductions). |
| `longPairingCode` | true/false | `false` | `true`: every pairing with this server uses a 10-digit code instead of 6 digits. See [PAIRING.md](PAIRING.md). |
| `privsep` | true/false | `true` | `false`: everything runs in one root process, as in 0.9.14. For diagnosis only. See [PRIVSEP.md](PRIVSEP.md). |
| `privsepUser` | number | `60931` | Numeric user and group of the network process, 1 to 4294967294. See [PRIVSEP.md](PRIVSEP.md). |
| `saveHistory` | true/false | `true` | `false`: chart history is kept in memory only. See [CLUSTER-DASHBOARD.md](CLUSTER-DASHBOARD.md). |
| `historySaveMinutes` | number | `10` | Minutes between two saves of the chart history, 1 to 1440. `0` counts as absent. |
| `metricsExportSeconds` | number | `60` | Seconds between two writes of the export file, 15 to 3600. `0` counts as absent. A longer interval lets the pool's disks sleep. See [CLUSTER-DASHBOARD.md](CLUSTER-DASHBOARD.md). |
| `metricsExportFile` | text | none | Full path of a `.prom` file in a folder on a pool that receives this server's readings once a minute. Empty: nothing is written. See [CLUSTER-DASHBOARD.md](CLUSTER-DASHBOARD.md). |

A test (`agent/internal/config/optional_test.go`) loads a file with no keys and a file with unknown keys and checks every default above, and fails when the agent reads a key that this table does not list.
