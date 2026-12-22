#!/bin/bash
# shellcheck disable=SC2016,SC2012,SC2010  # single-quoted bash -c bodies and ls on known directories are intentional here
# Checks what `make package` wrote to dist/: the .deb, its checksum and the
# side-loadable plugin-store tarball. Run after `make package`.
set -uo pipefail
# shellcheck source=tests/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
cd "$ROOT" || exit 2

VERSION=$(tr -d '[:space:]' <VERSION)
DEB=dist/mos-nodecontrol_${VERSION}_${ARCH}.deb
MD5=$DEB.md5
TARBALL=dist/mos-nodecontrol-${VERSION}-release.tar.gz
for f in "$DEB" "$MD5" "$TARBALL" dist/SHA256SUMS; do
  [ -f "$f" ] || {
    echo "missing $f (run 'make package')" >&2
    exit 2
  }
done

T=$(new_tmp)
trap 'rm -rf "$T"' EXIT

echo "== .deb"
check "file name ends _<arch>.deb as MOS's arch detection expects" test "$(sed -n 's/.*_\([a-z0-9]*\)\.deb$/\1/p' <<<"$DEB")" = "$ARCH"
check "control: Package is mos-nodecontrol" test "$(dpkg-deb -f "$DEB" Package)" = mos-nodecontrol
check "control: Version is $VERSION" test "$(dpkg-deb -f "$DEB" Version)" = "$VERSION"
check "control: Architecture is $ARCH" test "$(dpkg-deb -f "$DEB" Architecture)" = "$ARCH"

# The same compressor on every build machine (OL-021): dpkg-deb's default is
# xz on Debian and zstd on Ubuntu.
members=$(python3 -I -c '
import sys
with open(sys.argv[1], "rb") as f:
    if f.read(8) != b"!<arch>\n":
        sys.exit("not an ar archive")
    names = []
    while True:
        header = f.read(60)
        if len(header) < 60:
            break
        names.append(header[:16].decode().strip().rstrip("/"))
        size = int(header[48:58])
        f.seek(size + size % 2, 1)
print(" ".join(names))
' "$DEB")
check "the .deb is packed with xz whatever the build machine's default (found: $members)" test "$members" = "debian-binary control.tar.xz data.tar.xz"

contents=$(dpkg-deb --contents "$DEB")
has() { grep -qE "$1" <<<"$contents"; }
check "agent installed at /usr/bin/nodecontrold (0755)" has '^-rwxr-xr-x root/root .* \./usr/bin/nodecontrold$'
check "ctl installed in /usr/bin/plugins (0755)" has '^-rwxr-xr-x root/root .* \./usr/bin/plugins/nodecontrol-ctl$'
check "native adapter installed" has '\./usr/lib/mos-nodecontrol/runtime\.py$'
check "page entry point present" has '\./var/www/mos-plugins/nodecontrol/remoteEntry\.js$'
check "page manifest.json present" has '\./var/www/mos-plugins/nodecontrol/manifest\.json$'
# Fixed chunk names: a tab that loaded the page before an update must still
# find every file its old remoteEntry.js names (no content hash in names).
check "page chunks have fixed names" has '\./var/www/mos-plugins/nodecontrol/__federation_expose_Plugin\.js$'
check "page style sheet has a fixed name" has '\./var/www/mos-plugins/nodecontrol/style\.css$'
check "functions copy present" has '\./var/www/mos-plugins/nodecontrol/functions$'
only_expected=$(awk '{print $NF}' <<<"$contents" | grep -vE '^\./(usr(/bin(/plugins(/nodecontrol-ctl)?|/nodecontrold)?|/lib(/mos-nodecontrol(/(runtime|provision|compose_plan)\.py)?)?)?|var(/www(/mos-plugins(/nodecontrol(/.*)?)?)?)?)?/?$' || true)
check "only expected binaries, runtime helper and web assets" test -z "$only_expected"
check "nothing is installed into /boot or /etc" bash -c '! grep -qE " \./(boot|etc)/" <<<"$1"' _ "$contents"
scripts=$(dpkg-deb --ctrl-tarfile "$DEB" | tar -t | sed 's|^\./||' | grep -vE '^(control|)$' | sort | tr '\n' ' ')
case "$scripts" in
  "prerm " | "md5sums prerm ") pass "only a prerm maintainer script (it stays quick: MOS reinstalls at every boot)" ;;
  *) fail "unexpected control files: $scripts" ;;
esac

for section in --fsys-tarfile --ctrl-tarfile; do
  if dpkg-deb "$section" "$DEB" | python3 -I -c '
import sys, tarfile
with tarfile.open(fileobj=sys.stdin.buffer, mode="r|") as archive:
    for member in archive:
        if (member.uid or member.gid or member.mode & 0o7022
                or not (member.isdir() or member.isfile())
                or any("security.capability" in key for key in member.pax_headers)):
            sys.exit("unexpected ownership, permissions, capability or type for " + member.name)
'; then
    pass "package entries have restricted modes and ownership ($section)"
  else
    fail "package permissions or entry type ($section)"
  fi
done

dpkg-deb -x "$DEB" "$T/root"
if [ "$ARCH" = "$(dpkg --print-architecture)" ]; then
  check "the packaged agent reports version $VERSION" bash -c '"$1" -version | grep -q " $2 "' _ "$T/root/usr/bin/nodecontrold" "$VERSION"
  check "the packaged ctl reports version $VERSION" bash -c '"$1" version | grep -q " $2 "' _ "$T/root/usr/bin/plugins/nodecontrol-ctl" "$VERSION"
  check "the agent is a static binary" bash -c '! ldd "$1" >/dev/null 2>&1' _ "$T/root/usr/bin/nodecontrold"
fi
web=$T/root/var/www/mos-plugins/nodecontrol
check "plugin license is bundled" cmp -s "$web/LICENSE.txt" LICENSE
check "Go dependency notices include SQLite" grep -Fq modernc.org/sqlite "$web/THIRD-PARTY-NOTICES.txt"
check "musl copyright notice is bundled" grep -Fq COPYRIGHT-MUSL "$web/THIRD-PARTY-NOTICES.txt"
check "UI runtime licenses are bundled" grep -iq vue "$web/UI-LICENSES.md"
# Every third-party module shipped in the package is on the reviewed list
# with its licence, and has its notice in the package.
check "shipped third-party modules equal the reviewed list (packaging/dependencies.txt), each with its notice" \
  python3 -I -B tests/notices_check.py packaging/dependencies.txt "$web/THIRD-PARTY-NOTICES.txt" "$web/UI-LICENSES.md" \
  "$T/root/usr/bin/nodecontrold" "$T/root/usr/bin/plugins/nodecontrol-ctl"
manifest=$web/manifest.json
check "manifest.json: name and version" python3 -I -c 'import json,sys; m=json.load(open(sys.argv[1])); assert m["name"]=="nodecontrol" and m["version"]==sys.argv[2]' "$manifest" "$VERSION"
check "the packaged functions equals the repository's" cmp -s "$T/root/var/www/mos-plugins/nodecontrol/functions" functions

echo "== checksum"
check "the .md5 file verifies the .deb" bash -c 'cd dist && md5sum -c --quiet "$1"' _ "$(basename "$MD5")"
check "SHA256SUMS verifies" bash -c 'cd dist && sha256sum -c --quiet SHA256SUMS'

echo "== release tarball (plugin-store layout)"
mkdir -p "$T/plugins"
tar -xzf "$TARBALL" -C "$T/plugins"
P=$T/plugins/nodecontrol
without_vm_hooks() {
  local found
  found=$(find "$1" \( -name 'nodecontrol-vmhook*' -o -name 'nodecontrol-vmwatch*' -o -path '*/libvirt/hooks*' -o -name 'mos-nodecontrol-vm' \) -print -quit) || return 1
  test -z "$found"
}
check "the Debian package excludes the experimental VM helper and hooks" without_vm_hooks "$T/root"
check "the release archive excludes loose VM helpers and hooks" without_vm_hooks "$T/plugins"
check "top level is only nodecontrol/" test "$(ls "$T/plugins")" = nodecontrol
check "template.json present and valid" python3 -I -c 'import json,sys; t=json.load(open(sys.argv[1])); assert t["name"]=="nodecontrol" and t["tag"]==sys.argv[2] and t["version"]==sys.argv[2]' "$P/template.json" "$VERSION"
check "settings.json present" test -f "$P/settings.json"
check "one version folder, named plain X.Y.Z" test "$(ls -d "$P"/*/ | grep -cE "/[0-9]+\.[0-9]+\.[0-9]+/\$")" -eq 1 -a -d "$P/$VERSION"
check "only the version folder and packages/ are folders" test "$(ls -d "$P"/*/ | wc -l)" -eq 2 -a -d "$P/packages"
check "packages/packages equals the repository's packages list" cmp -s "$P/packages/packages" packages
check "version folder matches the boot script's pattern" bash -c 'ls -d "$1"/*/ | grep -qE "/[0-9]+\.[0-9]+\.[0-9]+/?\$"' _ "$P"
check "boot script's selection finds $VERSION" test "$(ls -d "$P"/*/ 2>/dev/null | grep -E '/[0-9]+\.[0-9]+\.[0-9]+/?$' | sort -V | tail -1)" = "$P/$VERSION/"
check "the version folder holds exactly one .deb" test "$(ls "$P/$VERSION"/*.deb | wc -l)" -eq 1
check "the .deb inside equals dist/" cmp -s "$P/$VERSION/$(basename "$DEB")" "$DEB"
check "the .md5 inside equals dist/" cmp -s "$P/$VERSION/$(basename "$MD5")" "$MD5"
check "functions inside equals the repository's" cmp -s "$P/$VERSION/functions" functions
check "plugin.config.js inside equals the repository's" cmp -s "$P/$VERSION/plugin.config.js" page/plugin.config.js
check "functions inside is executable" test -x "$P/$VERSION/functions"

finish
