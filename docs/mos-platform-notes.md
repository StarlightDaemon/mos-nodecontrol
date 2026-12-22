# MOS platform notes

What this plugin relies on in MOS, with the source each fact comes from. Read these before changing packaging, hooks or state handling.

**Scope:** MOS 0.6.3-stable; 0.6.4-stable is also supported since 0.9.14 (see "MOS 0.6.4" below). Sources are public upstream repositories, read on 2026-11-30 at the pinned commits below. Nothing was copied from them: MOS's API and frontend are AGPL-3.0, so this repository only cites file and line.

## Sources and pinned commits

| Short name | Repository | Commit | Licence at that commit |
|---|---|---|---|
| mos-api | `mos-nas/mos-api` | `e04778ed9803f731d3b2d0f562d55543ad6d5424` (2026-11-26) | AGPL-3.0-only (`LICENSE`, `package.json`) |
| mos-rootfs | `mos-nas/mos-rootfs` | `dbb231c9c5c63a02a4258522db2bb39e5a7d3b62` | GPL-3.0 (`LICENSE`) |
| mos-docs | `mos-nas/mos-docs` | `39f3413414cac43e54d1c2469d46b41707d5362d` (2026-11-30) | GPL-3.0 (`LICENSE`) |
| mos-releases | `mos-nas/mos-releases` | `d713e7aefb87c0aee3a9b94636c44bea643ec2ee` | GPL-3.0 (`LICENSE`) |
| mos-nethogs | `s3ppo/mos-nethogs` | `b8f2ee13ab8d26368fd3a5fa37c6c532626909de` (2026-06-09) | GPL-3.0 (`LICENSE`) |
| mos-frontend | `mos-nas/mos-frontend` | `3b01f46435b5773d49cbfe8f1d99c4d7be7bc6c6` (tag `0.1.350`, read 2026-12-05) | AGPL-3.0 |

Line numbers below refer to those commits. "mos-api" means `src/services/plugins.service.js` unless a file is named.

The mos-api commit is the repository head on the day of reading, not necessarily the code inside a 0.6.3-stable image. Whether the two match is unverified (OL-012). For MOS 0.6.4 the refs read are listed in "MOS 0.6.4 source facts" below (mos-rootfs and mos-frontend by exact tag, mos-api `d4455cf` by date). The plugin-installer lines cited here are unchanged at `d4455cf` (L969 to L1004, L1373 to L1384, L1508 and L1575 agree), so this section also holds for 0.6.4.

## How a plugin is installed

The installer is `installPlugin(templatePath, tag)` (mos-api L699 to L1050). For a Hub template and a release tag it does the following.

1. **Finds the release** through the GitHub API (any non-GitHub host is treated as Gitea): `releases/tags/<tag>` (L785 to L790; `_parseRepoUrl` L354 to L382).
2. **Picks the `.deb`** from the release's assets: those ending `.deb` whose name matches `_<arch>.deb` for the system architecture (`amd64`, `arm64`, `armhf`), else `_all.deb`. Exactly one is allowed per architecture, otherwise the install fails (L792 to L802, `_filterDebByArch` L266 to L285, `_extractArchFromDeb` L234 to L245). It also fetches an optional `<deb>.md5` asset and refuses a mismatch (L805, L949 to L954; the file may hold only the hash or `hash  filename`, L487 to L496).
3. **Downloads the repository's source tarball** for the tag (`/tarball/<tag>`, L831 to L848). It must be under 10 MB (L12, L838 to L845). It is GitHub's automatic source archive, not a build output.
4. **Reads `page/plugin.config.js` from the source tree** with regular expressions: the first `name:`, `version:` and `displayName:` that match `key:\s*['"]value['"]` (L861 to L880). The file is never executed.
5. **Creates `/boot/optional/plugins/<name>/<tag>/`**, where `<name>` is `plugin.config.js`'s `name` and `<tag>` is the release tag (L888 to L890). It copies in:
   - `settings.json` from the source root, into the plugin folder itself rather than the version folder (L893 to L899);
   - `staticfiles/` from the source root, if present (L901 to L911);
   - `functions` from the source root (L913 to L920);
   - `plugin.config.js` (L923) and the `.deb` and `.md5` (L944 to L947).
6. **Writes `template.json`** in the plugin folder: `name`, `displayName`, `description`, `version`, `tag`, `repository`, `driver`, `settings`, `icon`, `author`, `donate`, `support`, `homepage`, `installed_at` (L925 to L942). Hub-template values win over `plugin.config.js` for most fields.
7. **Runs the hooks:** `pre_install` (L969 to L981), then `dpkg -i --force-downgrade <deb>` (L984), then installs extra apt packages from a source-root `packages` file (L985, `_installAdditionalPackages` L506 to L548), then `install` (L990 to L1004). Each hook runs as `bash -c 'source functions; if declare -f <hook>; then <hook>; fi'` in the version folder. `pre_install` and `install` are limited to 60 seconds.
8. **Page files come from the `.deb`.** Nothing in the installer copies built page files to `/var/www/mos-plugins`. The reference plugin ships them inside its `.deb` (mos-nethogs `.github/workflows/build-plugin.yml`, step "Create package structure"). This plugin does the same.

### Answers to the scaffold handoff's unknowns

**1. Release layout.** There is no release tarball. MOS uses two things from the GitHub release and one from the source tree:

| From | What | This repository |
|---|---|---|
| Release asset | one `<name>_<version>_<arch>.deb` per architecture | `make package` writes `dist/mos-nodecontrol_<X.Y.Z>_amd64.deb` |
| Release asset | optional `<deb>.md5` | written next to the `.deb` |
| Source tarball of the tag | `page/plugin.config.js`, `functions`, `settings.json`, optional `staticfiles/`, optional `packages` | all at the paths MOS reads |

`template.json` is written by MOS; the plugin does not ship one. Evidence: L792 to L947. The "release tarball" in `dist/` is therefore this project's own side-loading aid (unknown 4), not something MOS fetches.

**2. Version folder name.** It is the release tag, verbatim (`pluginTagDir = <plugin dir>/<tag>`, L889). The boot script only considers folders matching `^[0-9]+\.[0-9]+\.[0-9]+$` (mos-rootfs `rootfs_files/etc/init.d/installplugins-mos` L54). A tag such as `v0.0.1` or `0.0.1-dev.1` installs fine but is ignored at the next boot. Tags must be plain `X.Y.Z`. The reference plugin's workflow also triggers only on tags starting with a digit (`'[0-9]*'`).

Related: MOS treats the first release GitHub lists as "latest" (`getReleases` L603 to L619), pre-releases included, and offers an update whenever the installed tag differs from it (`checkUpdates` L1124 to L1198). Do not publish pre-releases of this plugin.

**3. Uninstall.** `uninstallPlugin` (L1422 to L1572):
1. runs `uninstall` from the version folder's `functions` (L1496 to L1518);
2. runs `dpkg --purge <package>` (L1520 to L1527);
3. **deletes the whole `/boot/optional/plugins/<name>/` folder and `/var/www/mos-plugins/<name>/`** (L1541 to L1547) and the cache.

So anything kept inside the plugin's own folder is lost on uninstall. The node identity must live elsewhere. The default is `/boot/optional/mos-nodecontrol`, a sibling of `plugins/` (DECISIONS D-006). The boot script iterates only `/boot/optional/plugins/*` (L53), so a sibling folder is not mistaken for a plugin. Nothing else in MOS reads it either: at mos-rootfs `a4f919d` the only `/boot/optional` entries MOS reads are `scripts/`, `packages/`, `drivers`, the system-file folders `modprobe.d`, `ld.so.conf.d`, `sysctl.d` and `udev`, and `plugins/` (`rootfs_files/init`, `usr/local/bin/mos-start`, `etc/init.d/installplugins-mos`, `etc/init.d/stop-mos`); the API reads `plugins` and `drivers`. Read 2026-12-08 (OL-002). How the boot device's filesystem affects file modes is under "Boot sequence".

**4. Install from a local file.** Not through the API. `installPlugin` accepts only a Hub template path under `/var/mos/hub/repositories` and a tag, and always downloads from the repository host (L671 to L691, L784 to L834). Two other routes exist:
- A self-hosted Gitea instance works as a repository host, because every non-GitHub host is treated as Gitea (L354 to L382, L453 to L455). That needs a server, which is the maintainer's call.
- Side-loading by hand: the boot script needs only `/boot/optional/plugins/<name>/template.json` and a `<X.Y.Z>/` folder holding the `.deb` and `functions` (boot script L51 to L92). `dist/mos-nodecontrol-<X.Y.Z>-release.tar.gz` has exactly that layout. Extracting that tarball by hand is not yet tested on a node (OL-001), but the one-command installer writes the same layout, and that layout installs, boots and updates on test servers.

**5. MOS version.** `/etc/mos-release.json` (mos-api `src/services/mos.service.js` L5775, `getCurrentRelease` L5772 onward). The API accepts a nested `{"mos": {"version", "channel"}}` object or flat top-level keys, and builds `"<version>-<channel>"` with any suffix after a dot dropped from the channel (`alpha.4` becomes `alpha`) (L5840 to L5871). So `0.6.3` with channel `stable` is `0.6.3-stable`. The agent and `functions` read the file the same way. **The file's shape (closed OL-003, 2026-12-08):** it is written when the MOS image is built (mos-rootfs `a4f919d` `mos-json`, the final `jq -n` block) with exactly two top-level keys: `mos` (`version`, `build`, `recommended_kernel`, `channel`, `frontend`, `api`, `security_notice`) and `base` (a long list of package versions). 0.6.3 and 0.6.4 have the same keys. MOS's own scripts read only `.mos.version` and `.mos.channel` (`usr/local/bin/mos-start` L337, `mos-os_update` L7); the flat layout the API and the plugin also accept is never written. The file is far over 16 KiB, so the plugin's fallback reader for a server without `jq` would refuse it; MOS ships `jq`, so the normal path is taken.

**6. Hub repository format.** From mos-docs `docs/MOS-Hub/Creating-Your-Own-MOS-Hub-Repository.md` (L15 to L50, L113 to L126, L436 to L520) and mos-api `src/services/hub.service.js` (`_findInvalidField` L858 to L879):
- `maintainer.json` at the root; required for the repository to be recognised. Fields `maintainer` and `donation`, both strings.
- `plugins/<name>.json` with required `name`, `description`, `category` (array; case-sensitive values such as `System`), `repository`, `architecture` (array of `amd64`, `arm64`). Optional: `driver`, `icon`, `readme_url`, `author`, `homepage`, `support`, `donate`.
- A template with a wrongly typed field is skipped, not repaired.
- MOS decides whether a plugin is installed by comparing the template's `repository` URL with each installed plugin's `template.json` `repository` (hub.service.js L960 to L985), normalised to lower case without `.git` or a trailing slash. The URLs must therefore match exactly; `tests/pluginconfig_test.sh` checks this.

`hub/` in this repository is a template for that separate repository.

## Update flow

`updatePlugins` (L1199 to L1415) downloads the new `.deb` and source tarball, copies `functions`, `plugin.config.js` and the `.deb` into a new `<tag>/` folder, runs `dpkg -i`, then `plugin_update`, then deletes the old tag folder. Differences from install that matter:
- **`pre_install` does not run on update.**
- `settings.json` and `staticfiles/` are not copied on update (L1336). New settings keys in a later release will not reach existing nodes; the agent must treat every key as optional.
- The extra `packages` list **is** installed on update (L1371), as on install (L985).
- Updates are keyed by the folder name under `/boot/optional/plugins` (L1137 to L1170), so they work with the plugin id `nodecontrol`.

## Plugin name

On install, MOS derives one name from the repository (`repo` with a leading `mos-` removed, so `mos-nodecontrol` becomes `nodecontrol`, L734) and takes another from `plugin.config.js` (L874). The folder it creates uses the second (L888). The "is it already installed?" check uses the first (L737 to L773). If the two differ, that check never finds an existing install, so installing a different tag over an existing one does not remove the old tag folder or purge the old package first. The boot script still picks the newest `X.Y.Z` folder and `dpkg -i` replaces the package of the same name, so the visible effect would be a leftover folder.

The reference plugin has this mismatch (repository `mos-nethogs`, plugin name `mos-nethogs`). This plugin avoids it: the plugin id is `nodecontrol`, which equals the repository name without its `mos-` prefix (DECISIONS D-001, closed OL-005). `tests/pluginconfig_test.sh` enforces it.

The Debian package keeps the name `mos-nodecontrol`. MOS reads the package name from the `.deb` only to run `dpkg --purge` (L1481, L1523), so it does not have to match.

## Boot sequence

**Where it runs (mos-rootfs `a4f919d`, read 2026-12-08, OL-011).** `mos-start` runs, in order: SSH (L546), the operator's pre-start script (L549), **`install_plugins` (L550, which is `/etc/init.d/installplugins-mos start`, L101 to L103)**, then `mount_disks` (L553), Docker (L566), LXC (L567), the API (L570) and nginx (L571). So every plugin's `mos_start` runs before pools are mounted and before Docker, LXC, the API and the web server. No other caller of `installplugins-mos` was found; its `stop` action does nothing (L102), and the shutdown script `stop-mos` calls no plugin hook, so the agent is ended by the system's general shutdown.

**`/boot` file modes.** MOS mounts the boot device by label and supports vfat, ext4, btrfs and xfs (`init` L14 to L66). A vfat boot device is mounted with `dmask=77,fmask=177` (`init` L50), so files read as 0600 and folders as 0700; on ext4, btrfs and xfs MOS runs `chmod -R 600 /boot` at each boot (`init` L38 to L41), so files and folders become 0600. The agent's key and state checks accept both (no group or other bits). Anything placed under `/boot` that must stay executable, or be read by a non-root process, would be reset at boot. The LXC start checks are kept in the plugin's folder on the selected pool (`.mos-nodecontrol/identity/authority/`, INSTALL.md "Uninstalling"), not under `/boot`. Which type the test servers use is not recorded (OL-002).

The boot script is `/etc/init.d/installplugins-mos` (mos-rootfs; it requires only `$local_fs`, L6 to L11). For each directory in `/boot/optional/plugins/*` it (L51 to L92):
1. chooses the newest `X.Y.Z` folder (L54);
2. runs `dpkg -i` on the `.deb` there (L56 to L62), so **the package is reinstalled at every boot** from a fresh RAM root;
3. downloads and installs extra apt packages, if a `packages/packages` list exists (L64 to L72; needs network and may fail). Before the loop, MOS refreshes the package index once if any plugin has such a list (L25 to L28, 20 s limit). Per plugin: download 60 s, `dpkg -i` 30 s, `dpkg --configure -a` 15 s. Downloaded packages stay in the plugin's `packages/` folder, so a boot without network installs the copies already there. All of this runs before `mos_start` and before the pools mount, so this plugin's `packages` list (`zstd`, `acl`) can hold up the rest of MOS's boot by at most about two minutes when the network is slow or missing (see INSTALL.md);
4. runs `mos_start` from `functions` as `timeout -s KILL 300 bash -c '... mos_start' 2>&1 | logger` (L74 to L81). The function must exist or the step is skipped (exit 100 is ignored, L82 to L87).

Consequences built into this plugin:
- `mos_start` starts the agent fully detached with stdin, stdout and stderr on `/dev/null` and returns at once. The pipe to `logger` closes only when every holder has closed it. `tests/functions_test.sh` proves it with a real pipe.
- The network may not be up; the agent never needs it in 0.0.1.
- Plugins are processed one after another, so a slow `mos_start` delays the others.
- `dpkg -i` runs the package's maintainer scripts at every boot. This plugin ships only a quick `prerm`.
- `mos_start_after_services` is called by `start_autostart_plugins` (mos-rootfs `usr/local/bin/mos-start` L517 to L531), started in the background as the last step of boot (L575), with no time limit, only for the newest `X.Y.Z` folder, its output logged as "MOS Plugins: <name>". This plugin does not define it (OL-011; using it is optional, OL-072).
- `mos_osupdate` is called with the **kernel** version, and only by an update that replaces the kernel: `mos-os_update` L323 to L337 (argument `$KERNEL`) and `mos-kernel_update` L223 to L224. It runs in a subshell of the updater on the old system, before the restart, so the release file it could read is still the old one. An update that keeps the kernel never calls it. The hook runs in a subshell of the updater that sourced `functions`, so `$0` names that updater (`mos-os_update` or `mos-kernel_update`); this plugin's notice uses it to tell a MOS update from a kernel-only one. This plugin's `mos_osupdate` only sends a notice naming the supported versions; the real check is `mos_start` at the next boot.

## Query API (how the page talks to the agent)

`POST /mos/plugins/query` runs a command from `/usr/bin/plugins/` (`executeQuery`, L111 to L228):
- only a bare command name, no path (L120 to L124);
- a block list of names (L18 to L32) that includes `install`, `rsync`, `ssh`, `scp`, `sftp`, `eval`, `exec`, `tar`, `curl`, `dpkg`, `nohup`, `setsid`, `sh`, `bash`; `nodecontrol-ctl` is not on it;
- arguments may not contain `` ; & | ` $ ( ) { } [ ] < > `` or line breaks (L170);
- it runs the command through `bash` with a 10 second default timeout, 60 at most (L180 to L192);
- **a non-zero exit makes the API return stderr (or the error) instead of stdout** (L199 to L212). This is why `nodecontrol-ctl status` exits 0 and prints `{"status":"stopped", ...}` when the agent is down.

Plugin functions other than the lifecycle hooks can be run with `executefunction`; `pre_install`, `install`, `uninstall`, `mos_start`, `mos_start_after_services`, `plugin_update` and `mos_osupdate` cannot (L1575 to L1607).

## Frontend: sidebar, plugin pages and Dashboard cards

Read at the mos-frontend commit above, tag `0.1.350`, which is the frontend MOS 0.6.4-stable ships (named in its release file and shown on its Dashboard; the card was seen there, OL-034). MOS 0.6.3-stable ships `0.1.339`, which was not read.

| Fact | Source |
|---|---|
| The sidebar is a fixed list built in code (Dashboard, Storage, Network access, MOS Hub, Virtualization, Plugins, MOS tools, Settings). There is no hook for a plugin to add an entry. | `src/layouts/AppShell.vue` L256 to L281 |
| A plugin's page opens at `/plugins/<name>`, reached through **Plugins**. | `src/router/index.ts` L125 to L130; `src/views/pluginView.vue` |
| For every installed plugin whose manifest has `widget: true`, the Dashboard loads the federated module `./Widget` from the plugin's `remoteEntry.js` and shows it as a card. The card can be moved and hidden like MOS's own. No props are passed to it. | `src/views/dashboard.vue` L203 to L220; `src/composables/usePlugins.ts` L111 to L140 |
| The card's title is the translation `plugin_<name>.title`, else the plugin's display name. | `src/views/dashboard.vue` (`labelFor`) |
| mos-api keeps the manifest's `widget` field and defaults it to `false`. | mos-api `src/services/plugins.service.js` L75 to L77 |
| mos-api returns each plugin's `manifest.json` as it is, adding only that default and the update flag, so a new optional manifest field would reach the frontend with no API change. | mos-api `src/services/plugins.service.js` L68 to L92 |
| The layout that draws the sidebar never reads the plugin list; only the Plugins page, a plugin's page and the Dashboard do. Pages can emit `refresh-drawer` to make the layout reload its menu. Checked again on 2026-12-06 against the same tag, which is the frontend MOS 0.6.4-stable ships. | `src/layouts/AppShell.vue` L204, L341 to L344; `src/composables/usePlugins.ts` |

This plugin therefore sets `widget: true` and exposes `./Widget`, and adds nothing to the sidebar (OL-033).

## System figures and pools

| Fact | Source |
|---|---|
| MOS's own Dashboard figures (CPU load, memory, network counters) come from mos-api functions `getCpuLoad`, `getMemoryLoad` and `getNetworkDynamicCounters`. Read only to keep this plugin's numbers comparable; the plugin samples `/proc` and `/sys` itself and does not call them. | mos-api `src/services/system.service.js` |
| A pool is mounted at `/mnt/<pool name>`. | mos-api `src/services/mos.service.js` L963, L1040 to L1041 |
| The member disks of a mergerfs pool are mounted under `/var/mergerfs/`, not under `/mnt/`. Remote shares are mounted two levels down, at `/mnt/remotes/<server>/<share>`. | mos-api `src/services/mos.service.js` L1072 to L1095 |
| The plugin query route has no role check of its own in the routes file, but every request under `/api/v1/mos/…` first passes the router mounted at `/api/v1/mos`, which begins with `checkRole(['admin'])`: a user who is not an administrator is refused before the plugin runs (D-064; to confirm on a server, OL-035). | mos-api `src/routes/plugins.routes.js` L152; `src/index.js` L176 to L181; `src/routes/mos.routes.js` L673 |

The plugin lists as pools the filesystems mounted exactly one level under `/mnt/`, skipping tmpfs, overlay and network filesystems.

## Hook behaviour that shaped `functions`

- A failing `pre_install` does **not** stop the install. MOS sends an alert notification and carries on (L969 to L981: the error is caught and only reported). The same is true of `install` (L999 to L1004). `functions` therefore repeats the version check in `install`, `mos_start` and `plugin_update` and refuses to start the agent on an unsupported MOS.
- `install` and `pre_install` have a 60 second limit; `plugin_update` 10 minutes; `uninstall` 10 minutes.
- `functions` is sourced by several callers, so it has only function definitions (`tests/functions_test.sh` checks).

## Facts reported by the maintainer

These come from the maintainer's observations of live MOS 0.6.3-stable nodes, recorded in the scaffold handoff. **Checked against mos-rootfs `a4f919d` on 2026-12-08:** the root filesystem rebuilt at boot and `/var/log` on tmpfs (`init` L268; `/tmp` not seen there), `/boot` mounted from a labelled device (`init` L14 to L66), MOS based on Devuan 6 (the release file's `base` list), and `/boot/config` read and written by MOS's own scripts. Still as reported, not checked: device names changing between boots, a pool's `id` differing between nodes, and `start-stop-daemon` not being on `PATH`.
- The root filesystem runs in RAM; `/var/log` and `/tmp` are tmpfs; `/boot` and pools under `/mnt/<pool>` persist.
- `/boot/config` is MOS-owned; this plugin never writes there (the agent refuses a state directory inside it).
- Device names change between boots; pools are identified by name and carry a different `id` on each node.
- MOS API: `/api/v1`, Bearer tokens; read-only tokens work across nodes. Not used in 0.0.1.
- Devuan 6 with sysvinit; `start-stop-daemon` is at `/usr/sbin/start-stop-daemon` and may not be on `PATH`.

## Reference plugin

`s3ppo/mos-nethogs` at the pinned commit is the pattern for packaging. Its release workflow builds the page with Vite and Module Federation, lays out a `.deb` with the page in `/var/www/mos-plugins/<name>/`, the command in `/usr/bin/plugins/`, the `functions` and `settings.json` copied beside the page, and uploads the `.deb` and its `.md5` for a tag starting with a digit. It is GPL-3.0; nothing was copied, but the shape of `page/vite.config.js` follows it (OL-010).

It has no long-running daemon, so this plugin's detached agent has no upstream precedent.

## Workload contracts used by 0.0.2

The MOS API reference documents LXC start/stop/restart, the Docker Engine proxy and MOS Compose stack lifecycle. The plugin requests all Docker containers, including stopped ones, via /docker/containers/json?all=1. The stack list has an independent running boolean and includes stacks without a running service. The exact deployed response remains a guest acceptance check. [MOS API reference](https://docs.mos-official.net/docs/API/API-Reference/)

At the pinned mos-api commit above, src/services/dockercompose.service.js uses a boot master and an AppData working directory, and can reconstruct the latter during start. Stack removal can remove named volumes. The adapter keeps the MOS registration, compares its approved definition with the MOS details response and gates every service start with a locally owned permission file. MOS stack labels are distinct from Docker Compose project names. [Pinned Compose service](https://github.com/mos-nas/mos-api/blob/e04778ed9803f731d3b2d0f562d55543ad6d5424/src/services/dockercompose.service.js)

## MOS 0.6.4 source facts (read 2026-12-08)

Read from public source at refs that match MOS 0.6.4-stable: mos-rootfs tag `0.6.4-stable` (`a4f919d`), mos-frontend tag `0.1.350` (`3b01f46`), mos-docker-watchdog tag `v0.5.0` (`443b324`), mos-moby `e5fb080`, LXC tag `v7.0.0` (`e4415af`; the 0.6.4 release lists `lxc 7.0.0-mos`), and mos-api `d4455cf` (no tags; its date matches the API build named in the 0.6.4 release file, so a probable match only). Nothing here was tried on a server.

| Fact | Source | What the plugin does with it |
|---|---|---|
| nginx serves `/_plugins/` straight from `/var/www/mos-plugins/` with `Cache-Control: no-cache, no-store, must-revalidate`. File names and URLs carry no version. | mos-rootfs `rootfs_files/etc/nginx/mos.conf` L53 to L59; mos-frontend `src/composables/usePlugins.ts` L89 | Nothing to bust on the server side. |
| The frontend keeps each plugin's `remoteEntry.js` container and loaded component in memory for the life of the tab and never clears them; any error while loading gives `null`, shown as "Component could not be loaded". Visiting the page or showing the Dashboard card once loads the container. | mos-frontend `src/composables/usePlugins.ts` L27 to L30, L79 to L109; `src/views/pluginView.vue` L93, L98 to L99 | The page's files have fixed names (no content hash), so an old in-memory `remoteEntry.js` still finds every file after an update. The page also says when the agent reports a different version from the page in the tab, with a reload button. A tab that had already loaded a shared file (`metrics.js`) keeps the old one until it reloads. |
| MOS stores an LXC container's description and web-UI link as comment lines in its `config`: `#container_description=` and `#container_webui=` (first match, trimmed). Its list position is `#container_order=`; a container without it is listed last, by name. There is no other container index: the list comes from `lxc-ls --fancy`. | mos-api `src/services/lxc.service.js` L224 to L266, L299 to L404, L1007 to L1050, L1152 to L1219, L1431 to L1435 | A move carries the description and the web-UI link (`NOTES` in `runtime/provision.py`), not the list position. MOS opens the link with `window.open` (mos-frontend `src/views/lxc.vue` `showWebui`, replacing only `[ADDRESS]`), so only `http://` and `https://` links are carried; others stay behind and the plan says so. A destination on 0.9.20 or older refuses them, and the source then sends the placement again without them. |
| LXC autostart at boot is `lxc-autostart`, driven by `lxc.start.auto` in each container's `config`. | mos-rootfs `rootfs_files/usr/local/bin/mos-start` L226 to L237 | `lxc.start.auto` is carried over. The old copy is held by the pre-start gate, so it cannot start after a power cut. |
| LXC 7.0.0 applies each config line as it reads it. `lxc.net.N.type` clears every earlier key of device N; `lxc.cap.keep` and `lxc.cap.drop` exclude each other; list keys (`lxc.mount.entry`, `lxc.idmap`, `lxc.cgroup2.*`, `lxc.hook.*`, `lxc.environment`) append and an empty value clears the list; other keys: the last line wins; an unknown key stops the load. A failing pre-start hook makes `lxc-start` exit with 1 and log `Failed to run lxc.hook.pre-start for container "<name>"`. | lxc `src/lxc/confile.c` L400 to L453, L2426 to L2448, L2500 to L2546, L5495 to L5506; `src/lxc/conf.c` L3924 to L3948 | `lxc_order` is correct for the keys the plugin allows. `tests/provision_test.py` (`test_lxc_order_rules`) fails if a key whose position matters is added to `FIELDS` without changing `lxc_order` and `read_fields` first. |
| A failing pre-start hook makes `lxc_init` log `Failed to run lxc.hook.pre-start for container "<name>"` at ERROR and the start stop; `run_lxc_hooks` only returns -1. Each log line is `<prefix> [<name>] <time> <LEVEL> <module> - <file>:<function>:<line> - <message>`, at most 4096 bytes; `lxc-start -o <file> -l ERROR` writes ERROR and worse to that file. Network faults are logged by the `network` module (for example `No link for macvlan network device specified`), config faults by `parse` and `confile`, rootfs and mount faults as `Failed to setup rootfs`, `Failed to mount rootfs …`, `Failed to setup mount entries`. | lxc `src/lxc/start.c` L1035 to L1037, L2032, L2072; `src/lxc/conf.c` L300, L1180, L3401, L3776, L3820, L3924 to L3948; `src/lxc/log.c` L320 to L380; `src/lxc/log.h` L30; `src/lxc/network.c` L894, L3731, L4334; `src/lxc/parse.c` L135, L171; `src/lxc/confile.c` L5430 | The runtime helper starts a moved container with `-o <state>/startlogs/<id>.log -l ERROR`, reads at most 64 KiB of it and keeps only a class (`lxc_start_class` in `runtime/runtime.py`). The class is decided from the module and message fields, never the container's name. No log text leaves the helper (OL-064, D-049). |
| Compose stacks start at boot from `<appdata>/compose_<stack>` when their `compose-containers` entry has `autostart: true` (`docker-compose -f compose.yaml -f mos.override.yaml up -d`). Line 46 of that script tests `$stack` where `$STACK` seems meant, so at boot the override (and its `mos.backend=compose` label) may be left out. | mos-rootfs `rootfs_files/usr/local/bin/mos-docker_autostart` L35 to L54 | The plugin's Compose gate is a bind of the permit file inside `compose.yaml` itself, so it holds with or without the override. The plugin does not rely on the MOS labels on a stack started at boot. The suspected bug is unconfirmed (OL-069). |
| `mos-docker-watchdog` acts only on containers labelled `mos.backend=docker` that use another container's network (`container:<parent>`). When the parent starts normally it starts every such child whose `autostart` is true in `/var/lib/docker/mos/containers`; when the parent is recreated it recreates the children. It ignores Compose containers. | mos-docker-watchdog `docker_watchdog.go` L129, L194 to L198, L531 to L560, L1100 to L1158 | Nothing today: the plugin moves Compose projects, never single Docker containers. A future single-container move must set `autostart` to false in that index when it fences a container (OL-066). |

### Every way MOS 0.6.4 can start a container, and why a fenced source stays stopped

Read from source on 2026-12-08 (OL-066, D-050); not tried on a server. "Fenced" means the source after quarantine: for an LXC container its `config` is moved into the plugin's transfer folder and its `rootfs` renamed there too, and the pre-start hook (the start check) is in the moved config; for a Compose project the containers are removed (`compose down`), the permit file is moved away, and every service binds that permit file with `create_host_path: false`, so Docker cannot create or start a project container without it.

| How MOS starts it | Where | Why a fenced source cannot start |
|---|---|---|
| LXC autostart at boot: `mos-start` runs `mos-lxc_autostart`, which runs `lxc-containers start` (upstream `lxc-autostart`, containers with `lxc.start.auto = 1`) | mos-rootfs `rootfs_files/usr/local/bin/mos-start` L226 to L237; `mos-lxc_autostart` L3 to L9; lxc `config/init/common/lxc-containers.in` L18, L82, L89 | The container folder has no `config`, so LXC does not list it. A copy that still had one would run the start check, which refuses a workload this server does not own. |
| LXC start and restart from the WebUI or API (`lxc-start -n <name>`) | mos-api `src/services/lxc.service.js` L458 to L470 (start), L496 to L512 (restart) | Same: no `config`; the start check otherwise. |
| LXC start again after MOS's own backup, restore, conversion to btrfs, snapshot and snapshot restore (each stops the container, works, and starts it again if it was running) | mos-api `src/services/lxc.service.js` L2282, L2312, L2442, L2469 (backup), L2851 (restore), L2960 (btrfs), L3124 (snapshot), L3421, L3436 (snapshot restore) | Same for the container as it is. **Gap (OL-070):** restoring a MOS backup or snapshot that was taken before the container was prepared brings back a `config` without the start check; MOS would start that copy on the old server. |
| LXC and Docker restart after a UPS event (`restoreServices`) and after a SnapRAID sync (`restoreApplicationsAfterSync`): the names recorded as running are started again with `docker start <name>` and `lxc-start` | mos-api `src/services/nut.service.js` L368 to L415; `src/services/pools.service.js` L2888 to L2945 | A fenced LXC container has no `config`; a fenced Compose project has no containers left to start (`compose down` removed them), and a recreated one could not get its permit bind. |
| Docker containers at boot: every entry with `autostart: true` in `/var/lib/docker/mos/containers` gets `docker container start` | mos-rootfs `rootfs_files/usr/local/bin/mos-docker_autostart` L17 to L32 | The plugin moves no single Docker container. A Compose project's containers are not in that index. |
| Compose stacks at boot: `docker-compose … up -d` for each stack with `autostart: true` in `compose-containers` | mos-rootfs `rootfs_files/usr/local/bin/mos-docker_autostart` L35 to L54 | The permit file is gone, so Docker refuses to create the containers (bind source missing, `create_host_path: false`). This does not depend on `mos.override.yaml` (see OL-069). Seen on MOS 0.6.4 test servers on 2026-12-14 with 0.9.25: after a move, the old owner (stopped copy with autostart on) was restarted; Docker recorded only the creation of the project's network, no container was created or started there, and the project kept running on its new owner. The script's output goes to `/dev/null`, so no refusal text is kept. |
| Compose start, restart and save from the WebUI or API (`docker-compose -f compose.yaml -f mos.override.yaml up -d`) | mos-api `src/services/dockercompose.service.js` L733, L1566 to L1567, L1659 to L1663 | Same: no permit file. |
| Compose automatic update (`down`, `pull`, `up -d --remove-orphans`) | mos-rootfs `rootfs_files/usr/local/bin/mos-update_containers` L95 to L120 | Same: no permit file. On the owning server the plugin's images are pinned by digest, so `pull` changes nothing. |
| Docker container groups started from the WebUI (Docker API `POST /containers/<name>/start`) | mos-api `src/services/docker.service.js` L1674 to L1710 | Compose groups are refused there ("Use the compose API endpoints"); single containers are not moved by the plugin. |
| `mos-docker-watchdog`: starts or recreates network children (`--network container:<parent>`) of a `mos.backend=docker` parent | mos-docker-watchdog `docker_watchdog.go` L129, L194 to L198, L531 to L560, L1100 to L1158 | It ignores Compose containers. A pair that crosses the move boundary is now refused by the move check in both directions (D-050), so the watchdog never has one half of a moved pair. |
| dockerd itself, for containers with a restart policy (`always`, `unless-stopped`, `on-failure`) | Docker behaviour; MOS adds no policy of its own (mos-rootfs `mos-deploy_docker`, no `--restart`) | A fenced Compose project has no containers left. A recreated one could not get its permit bind. |

## Storage health sources (read 2026-12-08, D-063)

Same refs as the section above (mos-rootfs `a4f919d`, mos-api `d4455cf`). Nothing here was tried on a server.

| Fact | Source | What the plugin does with it |
|---|---|---|
| MOS runs smartd with `-n standby,q` on every disk and keeps its state in `/var/lib/smartmontools/smartd.<model>-<serial>.<ata|nvme|scsi>.state`; MOS's own SMART page reads these files ("no disk wakeup") and splits the name at its last hyphen. Hyphens inside the model and serial are written as underscores. | mos-api `src/services/smart.service.js` L12, L338, L601 to L640, L717 to L729, L1363, L1396 | Reads the same files every 30 minutes: attributes 5, 9, 187, 190/194, 197, 198, 199 and `ata-error-count`. Finds the kernel name by comparing with `/dev/disk/by-id`; keeps no serial. |
| `mos-snapraid <pool> <op>` creates `/run/snapraid/<pool>.socket` while it runs, writes the output to `/var/log/snapraid/<pool>-<op>` (RAM), judges a sync or scrub by `msg:fatal:` and `summary:exit:error`, writes a check's result as JSON (`errors`, `errors_unrecoverable`, `status`, `time`) to `/boot/config/snapraid/<pool>.results`, and with "preserve logs" renames the log to `<pool>-<date>-<op>`. A pool with parity has `/boot/config/snapraid/<pool>.conf`. | mos-rootfs `rootfs_files/usr/local/bin/mos-snapraid` L14 to L25, L75 to L91, L104 to L164 | Reads these (never writes): running, last sync and scrub with their outcome, last successful sync, last check. Keeps the last ones seen in its own record, since the logs go at reboot. |

## MOS 0.6.4 (checked 2026-12-05)

Checked from public sources only, for the 0.9.14 compatibility release:

- The `mos-releases` notes for 0.6.4-stable list kernel 6.18.66, Docker and QEMU updates, file operations, pool and SnapRAID changes and VM fixes. No item mentions plugins, hooks, the Hub or plugin installation.
- mos-api: the commits after the pinned `e04778e` up to `d4455cf` (2026-12-04) change only the VM and pool routes and services. `src/services/plugins.service.js` and `src/services/mos.service.js` (which reads `/etc/mos-release.json`) are unchanged, so everything above still applies at that commit.
- mos-rootfs commits from 2026-11-26 to 2026-12-05 change the netbird and tailscaled init scripts, `mos-api_cli`, `mos-snapraid` and the build workflow; none touches plugin installation at boot.
- mos-frontend 0.1.339 to 0.1.350 (18 commits) changes `src/views/dashboard.vue`, but no lines that load plugin widgets.
- A 0.6.4 `/etc/mos-release.json` keeps the nested `mos` object with `version` and `channel`, plus other fields and a `base` list (first 300 characters seen on a test server).

Not checked: whether the code inside the 0.6.4 image matches these repository commits (OL-012), and behaviour on a running 0.6.4 server. The full 0.6.4 release file has since been read from MOS's build sources (OL-003, closed 2026-12-08; see "How a plugin is installed", item 5). Accepting 0.6.4 in the version checks does not prove the plugin works there.


## VM inventory for evacuation (2026-12-20)

In mos-api at `d4455cf3b75488b39503f78ebc00db6baab71793`, `src/index.js` L175 and `src/routes/vm.routes.js` L187–197 expose the list at `GET /api/v1/vm/machines`. In `src/services/vm.service.js` L515–549 and L591–604, the list uses libvirt and can return defaults after a detail failure. It synchronizes the VM index, which writes a file even for a list request (L244–295). Evacuation uses one local read-only libvirt list including inactive guests instead. Missing access yields an explicit warning. The pinned source is a probable match for MOS 0.6.4 and does not establish the installed libvirt configuration.

## Read-only VM planning

The same pinned mos-api revision in the inventory note uses native domain information, block-device lists and definitions in `src/services/vm.service.js` L515–604. It can independently start guests at L809 and change autostart at L879–898. Its XML generator from L1123 includes CPU choices, firmware and writable NVRAM, TPM, disk and interface options. These are integration points to check against an installed system. The generator's validation at L1646–1676 can temporarily define a guest, so it is unsuitable for the read-only probe.

D-103 uses fixed local system libvirt queries. It reads domain and block information and advertised capabilities. It does not inspect disk contents, follow paths in XML, invoke MOS definition validation or infer shared storage. A physical CPU model match, version string or advertised live support does not prove that a particular guest can move between the two hosts.

## MOS ownership of mounted pools

In the pinned mos-api revision `d4455cf3b75488b39503f78ebc00db6baab71793`, `src/services/pools.service.js` L5387–5404 mounts a single-device pool. L5441–5447 then attempts a non-recursive change of the mount root to `mos:mos`, logging a warning if it fails. A newly mounted pool can therefore have a different owner from its child directories. Always verify actual ownership after each mount. D-112 leaves the mount root untouched.

For the local VM storage review compare the fixed runtime account to the KVM base label in [libvirt host capabilities](https://libvirt.org/formatcaps.html). An absent or ambiguous discretionary access control model, an unexpected UID or group, or a failed system query blocks the folder check. This check alone cannot establish which process will open a disk during a future start.

## Host change preflight

At mos-api revision `d4455cf3b75488b39503f78ebc00db6baab71793`, `src/services/mos.service.js` L2748–2760 reconciles interfaces before returning the list. The pool listing in `src/services/pools.service.js` L7315–7361 can save updated defaults. These routes are unsuitable for a no-change preview. Read local network and block device information using fixed commands and sysfs instead. The [lsblk manual](https://man7.org/linux/man-pages/man8/lsblk.8.html) describes explicit output columns, tree form and mount points. An empty filesystem field does not prove a disk is blank.

The network service keeps rollback state at L2197–2342. Its interface update can create bridges and change device roles at L3240–3327. The VLAN path at L3556–3644 can restart networking before it starts the rollback timer. Independent rollback must cover that interval. The pool service at L5147–5318 can initialize a device, register it and return a mount warning. Inspect the actual mount even on a successful reply. No live change provider is enabled (D-113).

### Matching saved ext4 pools (D-149, D-152)

At the pinned mos-api revision `d4455cf3b75488b39503f78ebc00db6baab71793`, `src/services/pools.service.js` L15–26 and L799–824 identify the existing pool index, decimal pool IDs and device metadata. L4734–4774 creates a single GPT partition during initialization. L5241–5299 saves the filesystem UUID, a single data slot, the automount choice and pool settings. L5387–5404 and L5441–5457 mount the pool and may adjust ownership or mount propagation. The `shared` setting concerns propagation. A false value cannot establish exclusive access to the disk.

The MOS single-device form in mos-frontend `3b01f46435b5773d49cbfe8f1d99c4d7be7bc6c6`, `src/views/pools.vue` L2935–2955 sends `create_keyfile: false` for plain storage. In the mos-api revision above, `src/routes/pools.routes.js` L1149–1157 passes through the options. `src/services/pools.service.js` L5158–5166 uses key-file creation only for encryption and L5278–5285 retains the supplied options. Allow the omitted or explicitly disabled flag only when encryption and shared propagation are both false. No key-file access is required.

Read the saved index directly. The preview never invokes the list, mount or initialization route. Use explicit [lsblk output columns](https://man7.org/linux/man-pages/man8/lsblk.8.html) and tree mode, then compare the parent and partition to sysfs. Check the held mount, block device and available space independently. Other layouts and incomplete registrations remain unverified.

## VM launch callbacks

The [libvirt hook reference](https://libvirt.org/hooks.html) documents QEMU startup, reconnect, stop, restore and migration. A failed reconnect can terminate a running guest. Scripts in a hook chain can filter the definition. Never call libvirt back from its hook. Account for existing scripts and startup ordering before enabling any such integration.

For libvirt 12.9.0, [qemu_process.c](https://github.com/libvirt/libvirt/blob/v12.9.0/src/qemu/qemu_process.c) L4871–4888 formats the current definition. L5617–5626 assigns a domain ID before preparation. L7835–7839 calls the start hook before the resource labelling at L7954. L8248–8268 can start the CPUs before the started notification. These source checks do not establish the callback payload on every supported MOS release.

D-114 checks the hypervisor's direct executable, [process start time](https://man7.org/linux/man-pages/man5/proc_pid_stat.5.html) and [process user IDs](https://man7.org/linux/man-pages/man5/proc_pid_status.5.html). Runtime-only changes in active XML can include aliases, local terminals, a storage index, an empty backing chain marker, a machine partition and dynamic DAC labels. A full active definition cannot substitute for an inactive approval.

## Private VM boot state

D-115 uses the same pinned ext4 mount check as D-109. Verify a root-only authority directory alongside the protected guests directory. The boot catalog contains the kernel boot identity, host and workload identifiers, local account IDs, pool, directory and disk components, disk sizes and registration digests. Store it outside the MOS plugin and away from the pool owner. A new boot cannot reuse this file.

The standalone command is a qualification target only. The repository installs no libvirt integration. Test the exact MOS configuration, mount order and existing hook chain before any deployment decision. A closed guest list is unsuitable for a host with unregistered workloads.

## Observing a native VM shutdown

D-116 uses a [kernel process descriptor](https://man7.org/linux/man-pages/man2/pidfd_open.2.html) and requires an exit indication for the exact admitted process. Check the executable, service identity, process start time, approved disk and read-only domain state while it is running. Compare [descriptor metadata](https://man7.org/linux/man-pages/man5/proc_pid_fd.5.html) without reading command lines, process environments or descriptor contents.

Libvirt can give the runtime account ownership of the disk while the guest is running. Validate the running disk against its approved inode and the process holding it. Only the stopped verifier may clear a reservation, after the original ownership and exact permissions return. The release callback in [libvirt 12.9.0](https://github.com/libvirt/libvirt/blob/v12.9.0/src/qemu/qemu_process.c) L8975–8978 follows the removal of the active domain ID at L8788. Its guest name alone cannot identify a specific attempt.

## Read-only checks on a running VM

In libvirt 12.9.0, [virsh-domain.c](https://github.com/libvirt/libvirt/blob/v12.9.0/tools/virsh-domain.c) L6284–6309 emits a numeric job type with `domjobinfo --rawstats`. Only a single zero result is treated as idle. L2883–2891 distinguishes a disk with no job from an active job. Confirm the exact disk identifier in the `blockjob --info` response. [virsh-domain-monitor.c](https://github.com/libvirt/libvirt/blob/v12.9.0/tools/virsh-domain-monitor.c) L1051 describes the successful `domblkerror` result with no errors. Use the C locale. Discard all raw diagnostics.

The [migration API](https://libvirt.org/html/libvirt-libvirt-domain.html#virDomainMigrateFlags) distinguishes suspended arrival, persistent XML, configuration protection, error policy, TLS and synchronous copying. [Client options](https://libvirt.org/manpages/virsh.html#migrate) are a local prerequisite. The [migration guide](https://libvirt.org/migration.html) describes different disconnect behavior for direct and peer-to-peer operation. Keep an interrupted handover blocked until independently verified. No mode in the plugin starts a native migration.

## Standalone Docker sources

In mos-api revision `d4455cf3b75488b39503f78ebc00db6baab71793`, `src/services/docker.service.js` L480–561 describes the container template and L569–662 saves it before deployment. Failure can leave that file in place. Use a separate runtime comparison.

In mos-rootfs revision `a4f919d2717517fbcfdf533b0fd779751ce09845`, `rootfs_files/usr/local/bin/mos-deploy_docker` L75–145 chooses the name, repository, network mode, privilege settings and ports. L151–194 can rewrite a bind source using the appdata directory, skip a missing path or add environment settings. L196–289 handles devices, labels, update policy and custom arguments. L290–361 handles update, recreate and launch. L362–416 records the repository, local image information and independent boot policy. An image ID fallback there is insufficient evidence of a repository digest.

[Docker inspection](https://docs.docker.com/reference/cli/docker/inspect/) can select individual runtime fields. [Writable-layer changes](https://docs.docker.com/reference/cli/docker/container/diff/), [volumes](https://docs.docker.com/engine/storage/volumes/) and [restart policy](https://docs.docker.com/engine/containers/start-containers-automatically/) need separate checks. A local comparison cannot demonstrate that a later start would be prevented.

[Docker’s OverlayFS documentation](https://docs.docker.com/engine/storage/drivers/overlayfs-driver/) describes the upper and lower layers and warns against changing files in the backing store. D-148 limits inspection to directory metadata and names. The kernel [documents the OverlayFS UUID](https://docs.kernel.org/filesystems/overlayfs.html) on the upper root and [uses a UUID-sized attribute](https://github.com/torvalds/linux/blob/master/fs/overlayfs/util.c). The [attribute list](https://man7.org/linux/man-pages/man2/listxattr.2.html) may omit [trusted attributes](https://man7.org/linux/man-pages/man7/xattr.7.html) when privileges are insufficient. Require that single marker at the root and check its length without retrieving its value. Missing or unexpected metadata blocks the observation.

Docker’s [container state](https://github.com/moby/moby/blob/master/api/types/container/container.go) separates the process flags, memory kills, runtime errors and exit status. Report a stopped process and its [exit outcome](https://docs.docker.com/engine/containers/run/#exit-status) separately. Neither verifies a successful write.

## Native VM data sockets

[Linux Unix socket credentials](https://man7.org/linux/man-pages/man7/unix.7.html) identify the peer at connection or listener creation. Check them on the accepted or connected descriptor. Linux 6.18 [net/core/sock.c](https://github.com/torvalds/linux/blob/v6.18/net/core/sock.c#L1791-L1841) also provides a kernel process descriptor for the peer. D-137 requires this second check as well as the independently pinned QEMU process. Missing support or a socket created by another service blocks transfer.

In libvirt 12.9.0 [virsh-domain-monitor.c](https://github.com/libvirt/libvirt/blob/v12.9.0/tools/virsh-domain-monitor.c#L165-L183), the reason for a migration pause differs from a user pause, an I/O error and post-copy. The [state command](https://github.com/libvirt/libvirt/blob/v12.9.0/tools/virsh-domain-monitor.c#L1216-L1235) prints both fields when requested. An incoming observation requires the C-locale result `paused (migrating)` before and after the XML queries. The [libvirt migration guide](https://libvirt.org/migration.html) describes separate sockets for VM state and disk traffic. Prove the actual socket creators and domain states on each supported MOS version before enabling this path.

## VM capacity estimates (D-150)

Linux [MemAvailable](https://man7.org/linux/man-pages/man5/proc_meminfo.5.html) estimates memory that can be used without swapping. Check the value against total memory from the same read. [fstatfs](https://man7.org/linux/man-pages/man2/statfs.2.html) gives available blocks on the held mount. Exclude reserved space. The selected pool can differ from the final VM storage location.

Compare with the configured memory and the virtual byte capacities from [virsh domblkinfo](https://www.libvirt.org/manpages/virsh.html#domblkinfo). Allocation on the source does not predict the full size of a local copy or the space needed for metadata and sidecars. A shared volume needs its own identity and writer checks.
