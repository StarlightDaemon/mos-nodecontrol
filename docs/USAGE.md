# Using MOS NodeControl

The foundation build displays the local node ID, public fingerprint, MOS release, uptime and pool state. Open MOS NodeControl in the MOS plugin list, or run `/usr/bin/plugins/nodecontrol-ctl status` on the node. A stopped agent returns a JSON status. Use `status --strict` to make an unreachable socket fail a script.

## Read-only discovery development build

The following commands are implemented on the development branch. Use a disposable system for acceptance. Each participating administrator must have a local root console, a private identity directory and a supported MOS release. On boot media that cannot enforce key permissions, enrollment refuses to proceed. Check that the node clocks agree.

1. Set the optional `peerListen` string in each node's plugin settings to its explicitly chosen private LAN address and port. Enclose IPv6 addresses in brackets. Every node needs a stable, directly reachable address. An omitted address keeps the listener disabled.
2. In each node's local UI or status command, read its public fingerprint. Compare fingerprints with the other administrator using an authenticated channel. Copy the remote fingerprint to the shell variable `peer_pin`.
3. On each node, run `nodecontrold peers invite "$peer_pin"` and give the resulting recipient-bound invitation to that peer's administrator. It expires in ten minutes.
4. On each recipient, run `nodecontrold peers accept "$peer_pin"`, paste the incoming invitation on standard input and press Enter. The command verifies the signature, expiration, recipient and fingerprint. Each direction needs its own invitation and acceptance.
5. Start the updated agent using its normal MOS lifecycle after initial enrollment. It loads its configured address on startup. Open the plugin page or run `nodecontrol-ctl peers` from the installed plugin binary directory. Repeat enrollment for each additional pair.
6. To revoke a pin locally, run `nodecontrold peers revoke "$peer_pin"`. The server rechecks trust for every request and connection. Repeat on each node holding the retired pin. `nodecontrold peers list` displays the local registry.

The dashboard shows the last successful observation during an outage. That cache is in memory. A restart clears it. Read-only discovery currently reports node resources and the configured pool. Workload inventory depends on the MOS adapter. No remote lifecycle or migration controls are available.
