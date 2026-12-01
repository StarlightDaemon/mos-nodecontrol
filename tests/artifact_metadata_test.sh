#!/bin/bash
# Round-trip an agent-owned synthetic tree. This lab-independent experiment
# checks GNU tar and zstd behavior, not MOS backup/import or privileged owners.
set -euo pipefail
# shellcheck source=tests/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
work=$(new_tmp)
trap 'rm -rf "$work"' EXIT
mkdir "$work/source" "$work/restored"
printf 'fixture\n' >"$work/source/data"
chmod 0640 "$work/source/data"
ln "$work/source/data" "$work/source/alias"
ln -s data "$work/source/link"
setfacl -m u:65534:r-- "$work/source/data"
python3 -I - "$work/source" <<'PY'
import os, pathlib, sys
p = pathlib.Path(sys.argv[1])
os.setxattr(p / "data", "user.nodecontrol.fixture", b"fixture")
with (p / "sparse").open("wb") as f:
    f.seek(4 * 1024 * 1024)
    f.write(b"end")
PY
tar --format=pax --acls --xattrs --sparse --numeric-owner --zstd -cf "$work/rootfs.tar.zst" -C "$work/source" .
# Only extract the locally generated fixture into a fresh private directory.
tar --acls --xattrs --numeric-owner --no-same-owner --same-permissions --zstd -xf "$work/rootfs.tar.zst" -C "$work/restored"
diff <(getfacl -cn "$work/source/data") <(getfacl -cn "$work/restored/data")
python3 -I - "$work" <<'PY'
import hashlib, os, pathlib, sys
root = pathlib.Path(sys.argv[1])
src, dst = root / "source", root / "restored"
for name in ("data", "sparse", "alias"):
    a, b = src / name, dst / name
    assert hashlib.sha256(a.read_bytes()).digest() == hashlib.sha256(b.read_bytes()).digest()
    sa, sb = a.stat(), b.stat()
    assert (sa.st_mode, sa.st_uid, sa.st_gid) == (sb.st_mode, sb.st_uid, sb.st_gid)
assert os.getxattr(dst / "data", "user.nodecontrol.fixture") == b"fixture"
assert (dst / "alias").samefile(dst / "data")
assert (dst / "link").readlink() == pathlib.Path("data")
assert (dst / "sparse").stat().st_blocks * 512 < (dst / "sparse").stat().st_size // 2
PY
echo 'PASS: content, mode, current uid/gid, ACL, user xattr, sparse allocation, hard link and symlink'
