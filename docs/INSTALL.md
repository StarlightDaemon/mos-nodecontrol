# Install MOS NodeControl

The private 0.9.4 kit supports MOS 0.6.3-stable on amd64.

1. In Windows Downloads, right-click the kit, choose **Extract All**, and open the extracted folder.
2. Double-click **Install.cmd**. Enter the target MOS hostname or IPv4 address. Windows OpenSSH verifies the host and uses your root SSH login. Installation preserves an existing node’s settings and data.
3. When the installer opens MOS, sign in using HTTPS. Choose **Plugins → MOS NodeControl → Open**. A fresh node prompts you to select its ext4 pool. An existing node keeps its identity.
4. Repeat on another MOS server. Follow the [operator guide](OPERATOR.md) to connect both MOS sessions, pair and inspect the workloads.

For a published distribution, MOS Hub installs the architecture-specific Debian package and the matching tagged plugin files. Hub publication and acceptance are pending. The private installer works without a published Hub listing. The Windows machine needs OpenSSH Client and the guest must accept root SSH access.

The [0.0.2 lab installation reference](LAB-INSTALL-0.0.2.md) records the earlier side-load procedure.
