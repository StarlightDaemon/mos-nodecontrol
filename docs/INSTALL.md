# Installing a development build

For the current graphical workflow, follow the [operator guide](OPERATOR.md). The instructions below describe the earlier 0.0.2 lab build and its console tools.


The current package targets MOS 0.6.3-stable on amd64. The maintainer has not published a Hub listing. Build from a checkout with `make test`, `make package` and `make test-package`. From dist, run `sha256sum -c SHA256SUMS` before transferring a build.

For a disposable node's side-load acceptance round, verify the matching archive against its SHA-256 on the node, check the plugin store for an existing installation, and stage the archive's nodecontrol directory under /boot/optional/plugins. On the next boot, MOS selects the plain X.Y.Z folder, installs the Debian package and invokes mos_start. Check the local status command and page against the testing checklist. Side-loading still requires confirmation on MOS.

For a published Hub build, the expected release assets are the architecture-specific Debian package and matching MD5 file. MOS also reads the tagged source archive for the hooks, settings and plugin descriptor. The side-load archive is for lab installation. See [platform notes](mos-platform-notes.md) for the observed installer behavior.

The default identity directory is /boot/optional/mos-nodecontrol. Keep it outside the plugin installation directory. Choose a mounted persistent pool for logs through the logPool setting. The settings file is exposed to MOS and accepts public configuration only. Uninstall through the MOS plugin interface. Verify that the process has exited and preserve the identity directory for reinstall.

## Installing 0.0.2 on a fresh disposable VM

Copy the side-load archive and its independently obtained SHA-256 to a mounted pool on the VM. Open the MOS root console in the directory containing the archive. The following block stages a fresh installation. Supply the actual pool name, this VM’s private address and chosen port, and the verified loopback MOS API base ending in /api/v1. The settings contain public configuration only.

```bash
(
set -eu
umask 077
read -rp 'Expected archive SHA-256: ' digest
archive=mos-nodecontrol-0.0.2-release.tar.gz
printf '%s  %s\n' "$digest" "$archive" | sha256sum -c -
read -rp 'Mounted ext4 pool name: ' pool
[[ $pool =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]*$ ]]
mountpoint -q "/mnt/$pool"
test "$(findmnt -no FSTYPE --mountpoint "/mnt/$pool")" = ext4
read -rp 'Private LAN listen address and port: ' listen
read -rp 'Loopback MOS API base: ' api
stage=$(mktemp -d "/mnt/$pool/nodecontrol-install.XXXXXX")
tar -xzf "$archive" -C "$stage"
state="/mnt/$pool/nodecontrol-state"
jq -n --arg p "$pool" --arg s "$state" --arg a "$api" --arg l "$listen" \
  '{logPool:$p,stateDir:$s,mosAPIBase:$a,peerListen:$l}' > "$stage/nodecontrol/settings.json"
store=/boot/optional/plugins
mkdir -p "$store"
test ! -e "$store/nodecontrol"
cp -R "$stage/nodecontrol" "$store/"
sync
)
```

Reboot the disposable guest through MOS. Open the plugin page and run the following at its console.

```bash
/usr/bin/plugins/nodecontrol-ctl status --strict
dpkg-query -W -f='${Version}\n' mos-nodecontrol
```

Expect version 0.0.2 and a node UUID. Repeat on the other test guests. Pair using the public fingerprints and unlock read-only discovery. Complete that check on the nodes before supplying write authority. Each node should have a different identity.

For a VM with an earlier build, preserve its existing settings, identity and authority. On the pool, extract the new archive into a fresh staging directory and verify its checksum first. Copy only the new version directory into the existing plugin store, update the store's template.json from the verified archive, then reboot. The boot installer selects the highest numeric version. Preserve the original template alongside the staging files for recovery. Changing stateDir after adoption requires a coordinated identity and fence recovery.
