# Installing a development build

The current package targets MOS 0.6.3-stable on amd64. The maintainer has not published a Hub listing. Build from a checkout with `make test`, `make package` and `make test-package`. From dist, run `sha256sum -c SHA256SUMS` before transferring a build.

For a disposable node's side-load acceptance round, verify the matching archive against its SHA-256 on the node, check the plugin store for an existing installation, and stage the archive's nodecontrol directory under /boot/optional/plugins. On the next boot, MOS selects the plain X.Y.Z folder, installs the Debian package and invokes mos_start. Check the local status command and page against the testing checklist. Side-loading still requires confirmation on MOS.

For a published Hub build, the expected release assets are the architecture-specific Debian package and matching MD5 file. MOS also reads the tagged source archive for the hooks, settings and plugin descriptor. The side-load archive is for lab installation. See [platform notes](mos-platform-notes.md) for the observed installer behavior.

The default identity directory is /boot/optional/mos-nodecontrol. Keep it outside the plugin installation directory. Choose a mounted persistent pool for logs through the logPool setting. The settings file is exposed to MOS and accepts public configuration only. Uninstall through the MOS plugin interface. Verify that the process has exited and preserve the identity directory for reinstall.
