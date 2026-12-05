# Install MOS NodeControl

For MOS 0.6.3-stable on amd64. Test build: use disposable test machines only.

Install on every server you want to manage, then pair them (see the [operator guide](OPERATOR.md)).

## Before you start (optional)

This read-only check prints PASS, WARN or FAIL for each requirement (MOS version, architecture, an ext4 pool, required tools, GitHub reachable) and saves a detailed report under `/tmp`. Paste it into the MOS WebUI terminal:

```bash
curl -fsSL https://raw.githubusercontent.com/StarlightDaemon/mos-nodecontrol/main/tools/preflight.sh | bash
```

## Option 1: MOS Hub (recommended)

In the MOS WebUI of each server:

1. **Settings → System Configuration → MOS Hub Settings.** Turn on the MOS Hub. Add the repository `https://github.com/StarlightDaemon/mos-nodecontrol`, save, then select **Refresh**.
2. **MOS Hub → Plugins → MOS NodeControl → Install.** MOS downloads the newest release from GitHub and installs it.
3. **Plugins → MOS NodeControl → Open.** If MOS is open over plain HTTP, the page shows only **Open over HTTPS**: select it and accept the browser's certificate warning (MOS uses its own certificate). Select **Choose storage**, pick a mounted ext4 pool, select **Use pool**, wait for **Healthy**, then select **Connect MOS session**.

MOS shows updates for the plugin in its normal update check. Uninstall it from the MOS plugin list.

## Option 2: one command in the MOS terminal

Open the MOS WebUI terminal (it runs as root) and paste:

```bash
curl -fsSL https://github.com/StarlightDaemon/mos-nodecontrol/releases/latest/download/install.sh -o /tmp/nc-install.sh && bash /tmp/nc-install.sh
```

It ends with `MOS NodeControl <version> is running and staged for boot.` Then do step 3 above. The installer checks the MOS version, verifies its embedded package, keeps an existing node's identity, and restores the previous version if anything fails. It also installs `zstd` and `acl` (needed for moves), as a Hub install does; if that download fails it warns and carries on, and MOS retries at the next boot. It writes the same plugin record as a Hub install, so the MOS Hub should recognise it and offer later updates (not yet confirmed on a MOS server).

## Verify

- The plugin page shows **Healthy**, the version and a node ID.
- In the MOS terminal, this prints `"status":"ok"`, the node ID and the version:

  ```bash
  /usr/bin/plugins/nodecontrol-ctl status
  ```

## Release assets

Each [GitHub release](https://github.com/StarlightDaemon/mos-nodecontrol/releases) carries the `.deb` and `.md5` that MOS installs, `install.sh`, the side-load archive and `SHA256SUMS`.
