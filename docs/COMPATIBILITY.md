# Compatibility

| Configuration | Local evidence | MOS acceptance |
|---|---|---|
| MOS 0.6.3-stable, amd64, sysvinit | Hook fixtures, Go tests and package inspection for foundation | Installation, WebUI role checks, reboot, update and uninstall pending |
| MOS 0.6.3-stable, arm64 | Foundation binaries cross-compiled in scaffold record | Runtime untested |
| Other or unreadable MOS release | Foundation hooks check version before startup | New migrations must remain disabled until separately validated |
| Privileged directory-backed LXC on ext4, single LAN | Target for offline migration | Archive fidelity, start-path fencing, MAC handling and independent network observation pending |
| Docker Compose, named volumes, explicitly mapped binds | Target for offline project migration | Restart policies, application consistency and destination checks pending |

A migration eligibility decision must record MOS and agent versions at both ends, protocol version, workload kind, architecture, required CPU features, storage and network mapping. Unknown capability results block new migrations. Existing fences must continue through an upgrade, even when new operations are suspended. Revalidate L20–L26 and L30 after changes to MOS boot, LXC discovery or plugin removal. Runtime support requires a dated evidence entry in TESTING.md.
