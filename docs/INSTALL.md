# Install MOS NodeControl

For MOS 0.6.3-stable or 0.6.4-stable on amd64. Test build: use disposable test machines only.

Install on every server you want to manage, then pair them (see the [operator guide](OPERATOR.md)).

## Before you start (optional)

This read-only check prints PASS, WARN or FAIL for each requirement (MOS version, architecture, an ext4 pool, required tools, GitHub reachable) and saves a detailed report under `/tmp`. Paste it into the MOS WebUI terminal:

```bash
curl -fsSL https://raw.githubusercontent.com/StarlightDaemon/mos-nodecontrol/main/tools/preflight.sh | bash
```

## Option 1: MOS Hub (recommended)

In the MOS WebUI of each server:

1. Open **MOS Hub**, choose the **⋮** menu at the top right → **Repositories**, and add `https://github.com/StarlightDaemon/mos-nodecontrol`.
2. Find **MOS NodeControl** in the MOS Hub and choose **Install**. MOS downloads the newest release from GitHub and installs it.
3. **Plugins → MOS NodeControl → Open.** If MOS is open over plain HTTP, the page shows only **Open over HTTPS**: select it and accept the browser's certificate warning (MOS uses its own certificate). Select **Choose storage**, pick a mounted ext4 pool, select **Use pool**, wait for **Healthy**, then select **Connect MOS session**.

MOS shows updates for the plugin in its normal update check. Uninstall it from the MOS plugin list; read [Uninstalling](#uninstalling) first.

## Option 2: one command in the MOS terminal

Open the MOS WebUI terminal (it runs as root) and paste:

```bash
curl -fsSL https://github.com/StarlightDaemon/mos-nodecontrol/releases/latest/download/install.sh -o /tmp/nc-install.sh && bash /tmp/nc-install.sh
```

It ends with `MOS NodeControl <version> is running and staged for boot.` Then do step 3 above. The installer checks the MOS version, verifies its embedded package, and checks the node ID and fingerprint if it could read them before the upgrade. A same-version retry requires the stored package and boot hooks to match the installer. If they differ, use a newer release.

If package installation, startup or the readiness check fails during an upgrade, the installer tries to reinstall the previous staged version. A first install or same-version retry has no earlier version to restore. Check the version, identity and health afterwards even if the installer reports a successful rollback.

The installer also installs `zstd` and `acl` (needed for moves), as a Hub install does, unless both are installed already and MOS keeps their package files in the plugin's folder (the usual case at an update): then it fetches nothing and asks no package source; if that download fails it warns and carries on, and MOS retries at the next boot. It writes the same plugin record as a Hub install, so the MOS Hub should recognise it and offer later updates (not yet confirmed on a MOS server).

## Verify

- The plugin page shows **Healthy**, the version and a node ID.
- In the MOS terminal, this prints `"status":"ok"`, the node ID and the version:

  ```bash
  /usr/bin/plugins/nodecontrol-ctl status
  ```

## Extra packages and boot time

MOS NodeControl asks MOS to install two small Debian packages, `zstd` and `acl`, which moves use (the `packages` file in the repository). MOS downloads them at install and update and installs them again at every boot, from copies it keeps in the plugin's folder. At boot this happens early, before MOS mounts the pools and starts Docker, LXC and its web interface: MOS refreshes its package list (up to 20 seconds) and then, for this plugin, tries a download (up to 60 seconds) and installs the kept copies (up to 45 seconds). When the network is slow or missing at boot, this can hold up the rest of MOS's boot by up to about two minutes. MOS's own time limits end each step, and the kept copies still install without the network. The limits are in MOS's boot script `/etc/init.d/installplugins-mos`.

## Going back to an older version

**Before you install 0.9.8 or an earlier release on a server that is paired, remove its links first** (**Remove link** on each linked server under **Manage → Linked servers**), and pair again afterwards. Releases since 0.9.9 keep the list of paired servers in a newer form that 0.9.8 and earlier cannot read. Going back to 0.9.9 or later needs nothing for the links.

**LXC start checks after going back.** When this version starts, it rewrites the start checks of adopted and moved LXC containers in its own form: the check compares the container's name itself, then calls the decision program in the same way 0.9.20 and earlier did. So after going back to 0.9.20 or an earlier release, a container this server owns still starts, a moved-away one stays stopped, and a copy under another name is still refused. **Finish every LXC move before going back, and do not start an LXC move while the older release runs.** The older release does not recognise the rewritten check: adopting a container this server already adopted is refused first, with "workload authority is absent, stale or conflicts with this transaction"; a move records the fence first and is then refused ("existing hook differs"), so that container does not start again after it stops, on either server, until this version is installed again and the move is resumed. Never on two servers at once. Development builds made between 0.9.20 and this fix wrote a check that 0.9.20 cannot run; this version rewrites those too when it starts, so start it once before going back.

## Updating a group of servers

Update every server before you move workloads between them. From 0.9.16 the servers sign their control messages for each other ([PRIVSEP.md](PRIVSEP.md), "Signed control messages"), and a server on 0.9.15 or older cannot. Between an updated and a not yet updated server, a move, a placement and **Remove retained source data** are refused with a message that says which server to update; nothing is stopped or changed. Finish every move that is running before you start updating: a move that is half done while only one of its two servers is updated stays stopped, with the workload started on neither, until the other server is updated and the move is tried again. Everything else (the views, pairing, starting and stopping workloads) works across versions. The **Versions** section on the Cluster view shows which servers are behind.

## Uninstalling

Uninstall from the MOS plugin list. MOS removes the package and the plugin's folder in `/boot/optional/plugins/`. The plugin stops its agent and keeps its own state on purpose: the node identity, the list of linked servers, the move records and any retained copies of moved workloads stay in `.mos-nodecontrol` on the pool you chose (and, before a pool was chosen, in `/boot/optional/mos-nodecontrol`), with the location record `/boot/optional/mos-nodecontrol-location.json`. Installing again picks them up.

**LXC containers keep their start check.** Every container the plugin adopted or moved has a line `lxc.hook.pre-start = …/.mos-nodecontrol/identity/authority/<workload>.hook` in its MOS settings file. That check keeps deciding after an uninstall, with a copy of the plugin's decision program kept beside it: a container this server owns still starts; a container that was moved away (fenced) stays stopped, so it never runs on two servers. Two cases refuse every start of a gated container until the plugin is installed again: an update to a MOS version the plugin does not list, and a start check whose copy of the decision program is missing (it then says "the start check program is missing"). A Compose project that was moved here keeps its start permit file and starts as before; one that was moved away stays without one.

To see the start checks before you uninstall, run in the MOS terminal:

```bash
/usr/bin/nodecontrold gates
```

Each line gives a workload ID, its container name, `may-start-here=yes` (this server owns it) or `no`, and the form of the check. To free a container this server owns from the plugin for good, remove its `lxc.hook.pre-start` line from its settings file in MOS's LXC folder after uninstalling. Never do that for a line that says `may-start-here=no`: that container runs on another server.

**To remove everything** after uninstalling (only when you will not use MOS NodeControl on this server again, and after the step above for every container this server owns): delete the folder `.mos-nodecontrol` on the pool you chose, the folder `/boot/optional/mos-nodecontrol` and the file `/boot/optional/mos-nodecontrol-location.json`. Any start check still left in a container's settings file then refuses every start of that container ("the start check program is missing"). The folder also holds retained copies of moved workloads; look inside before deleting. Installing again afterwards starts a new server with a new ID, which must be paired again.

## Settings file

Most servers never edit it. Every key, its default and the rules are in [SETTINGS.md](SETTINGS.md).

## Release assets

Each [GitHub release](https://github.com/StarlightDaemon/mos-nodecontrol/releases) carries the `.deb` and `.md5` that MOS installs, `install.sh`, the side-load archive and `SHA256SUMS`.
