#!/bin/bash
# Assembles the release files in dist/ from the built parts.
#
# Inputs (run `make build` first; `make package` does both):
#   agent/bin/$ARCH/nodecontrold, nodecontrol-ctl   static binaries
#   page/dist/nodecontrol/                          built Vue plugin page
# Environment: VERSION (default: contents of VERSION), ARCH (default amd64).
#
# Outputs in dist/:
#   mos-nodecontrol_<V>_<ARCH>.deb         the package MOS installs
#   mos-nodecontrol_<V>_<ARCH>.deb.md5     its checksum (MOS verifies it)
#   mos-nodecontrol-<V>-release.tar.gz     the same files laid out as MOS keeps
#                                          them under /boot/optional/plugins,
#                                          including packages/packages
#                                          (for side-loading and inspection)
#   SHA256SUMS
#
# Upstream's installer fetches the .deb and its .md5 from the GitHub release,
# plus the repository's source tarball for `functions`, `settings.json` and
# page/plugin.config.js. See docs/mos-platform-notes.md.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

NAME=mos-nodecontrol # Debian package name; also used in the file names
PLUGIN=nodecontrol   # MOS plugin id: plugin.config.js name, MOS's folder name
VERSION=${VERSION:-$(tr -d '[:space:]' <VERSION)}
ARCH=${ARCH:-amd64}
REPO_URL=https://github.com/StarlightDaemon/mos-nodecontrol

if ! [[ $VERSION =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "VERSION must be plain X.Y.Z (got '$VERSION'); MOS ignores any other version folder" >&2
  exit 1
fi

AGENT_BIN=agent/bin/$ARCH/nodecontrold
CTL_BIN=agent/bin/$ARCH/nodecontrol-ctl
PAGE_DIST=page/dist/$PLUGIN
for f in "$AGENT_BIN" "$CTL_BIN" "$PAGE_DIST/remoteEntry.js" "$PAGE_DIST/manifest.json"; do
  [ -e "$f" ] || { echo "missing build output: $f (run 'make build')" >&2; exit 1; }
done

# Reproducible output: timestamps come from the commit (or a fixed date).
if [ -z "${SOURCE_DATE_EPOCH:-}" ]; then
  SOURCE_DATE_EPOCH=$(git log -1 --format=%ct 2>/dev/null || echo 1764460800)
fi
export SOURCE_DATE_EPOCH
STAMP=$(date -u -d "@$SOURCE_DATE_EPOCH" +%Y-%m-%dT%H:%M:%S.000Z)

DIST=$ROOT/dist
rm -rf "$DIST"
mkdir -p "$DIST"
STAGE=$(mktemp -d "$DIST/.stage.XXXXXX")
trap 'rm -rf "$STAGE"' EXIT

# --- the .deb ---------------------------------------------------------------
PKG=$STAGE/pkg
WEB=$PKG/var/www/mos-plugins/$PLUGIN
install -d -m 0755 "$PKG/usr/bin/plugins" "$WEB" "$PKG/DEBIAN"
install -m 0755 "$AGENT_BIN" "$PKG/usr/bin/nodecontrold"
install -D -m 0644 runtime/runtime.py "$PKG/usr/lib/mos-nodecontrol/runtime.py"
install -D -m 0644 runtime/provision.py "$PKG/usr/lib/mos-nodecontrol/provision.py"
install -D -m 0644 runtime/compose_plan.py "$PKG/usr/lib/mos-nodecontrol/compose_plan.py"
install -m 0755 "$CTL_BIN" "$PKG/usr/bin/plugins/nodecontrol-ctl"
cp -R "$PAGE_DIST/." "$WEB/"
python3 -I -B packaging/notices.py "$AGENT_BIN" "$CTL_BIN" > "$WEB/THIRD-PARTY-NOTICES.txt"
install -m 0644 LICENSE "$WEB/LICENSE.txt"
install -m 0755 functions "$WEB/functions"
install -m 0644 settings.json "$WEB/settings.json"
find "$WEB" -type d -exec chmod 0755 {} +
find "$WEB" -type f ! -name functions -exec chmod 0644 {} +
install -m 0755 packaging/deb/prerm "$PKG/DEBIAN/prerm"

INSTALLED_KB=$(du -sk --exclude=DEBIAN "$PKG" | cut -f1)
cat >"$PKG/DEBIAN/control" <<EOF
Package: $NAME
Version: $VERSION
Architecture: $ARCH
Maintainer: StarlightDaemon <StarlightDaemon@users.noreply.github.com>
Section: admin
Priority: optional
Homepage: $REPO_URL
Installed-Size: $INSTALLED_KB
Description: MOS NodeControl: one control for independent MOS servers
 Community plugin for MOS. Runs a small agent (nodecontrold) that keeps a
 persistent node identity and reports health, and installs the plugin page.
 This is not an official MOS component.
EOF

DEB=${NAME}_${VERSION}_${ARCH}.deb
# The compressor, its level and one thread are named, not left to dpkg-deb's
# default: the default differs between systems (xz on Debian, zstd on
# Ubuntu), so the same source gave different package bytes on two machines
# (OL-021). xz is what every dpkg reads.
dpkg-deb --root-owner-group -Zxz -z6 --threads-max=1 --build "$PKG" "$DIST/$DEB" >/dev/null
(cd "$DIST" && md5sum "$DEB" >"$DEB.md5")

# --- the side-loadable plugin-store tree ------------------------------------
STORE=$STAGE/store/$PLUGIN
install -d -m 0755 "$STORE/$VERSION"
install -m 0644 settings.json "$STORE/settings.json"
install -m 0755 functions "$STORE/$VERSION/functions"
install -m 0644 page/plugin.config.js "$STORE/$VERSION/plugin.config.js"
install -m 0644 "$DIST/$DEB" "$DIST/$DEB.md5" "$STORE/$VERSION/"
# Same place MOS keeps the extra-package list after a Hub install.
install -D -m 0644 packages "$STORE/packages/packages"
cat >"$STORE/template.json" <<EOF
{
  "name": "$PLUGIN",
  "displayName": "MOS NodeControl",
  "description": "One control for independent MOS servers",
  "version": "$VERSION",
  "tag": "$VERSION",
  "repository": "$REPO_URL",
  "driver": false,
  "settings": false,
  "icon": null,
  "author": "StarlightDaemon",
  "donate": null,
  "support": "$REPO_URL/issues",
  "homepage": "$REPO_URL",
  "installed_at": "$STAMP"
}
EOF

TARBALL=${NAME}-${VERSION}-release.tar.gz
tar --sort=name --owner=0 --group=0 --numeric-owner \
  --mtime="@$SOURCE_DATE_EPOCH" --format=gnu \
  -C "$STAGE/store" -cf - "$PLUGIN" | gzip -n -9 >"$DIST/$TARBALL"

(cd "$DIST" && sha256sum "$DEB" "$DEB.md5" "$TARBALL" >SHA256SUMS)

echo "Built in dist/:"
(cd "$DIST" && ls -l -- *.deb *.md5 *.tar.gz SHA256SUMS)
