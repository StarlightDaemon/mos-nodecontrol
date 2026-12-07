#!/bin/bash
# Checks the binaries inside the .deb against the architecture the package
# claims, without running them (OL-020). tests/package_test.sh runs the
# binaries only when the package is for the machine that built it; this test
# reads the ELF headers, so it says the same things about a cross-built
# package (`make package ARCH=arm64`): the right processor, 64-bit
# little-endian, no dynamic loader and no shared libraries (a static binary),
# and the version text built in.
#
# Run after `make package ARCH=<arch>` as part of `make test-package`.
set -euo pipefail
# shellcheck source=tests/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
cd "$ROOT"

VERSION=${VERSION:-$(tr -d '[:space:]' <VERSION)}
ARCH=${ARCH:-amd64}
DEB=dist/mos-nodecontrol_${VERSION}_${ARCH}.deb
[ -f "$DEB" ] || { echo "missing $DEB (run 'make package ARCH=$ARCH')" >&2; exit 1; }

case "$ARCH" in
  amd64) machine=62 ;;  # EM_X86_64
  arm64) machine=183 ;; # EM_AARCH64
  *) echo "no ELF machine number known for ARCH=$ARCH" >&2; exit 1 ;;
esac

T=$(new_tmp)
trap 'rm -rf "$T"' EXIT
dpkg-deb -x "$DEB" "$T/root"

failures=0
echo "== binaries for $ARCH"
for bin in usr/bin/nodecontrold usr/bin/plugins/nodecontrol-ctl; do
  if out=$(python3 -I - "$T/root/$bin" "$machine" "$VERSION" <<'PY'
import struct, sys
path, machine, version = sys.argv[1], int(sys.argv[2]), sys.argv[3]
data = open(path, "rb").read()
problems = []
if data[:4] != b"\x7fELF":
    sys.exit("not an ELF file")
if data[4] != 2:
    problems.append("not 64-bit")
if data[5] != 1:
    problems.append("not little-endian")
e_type, e_machine = struct.unpack_from("<HH", data, 16)
if e_machine != machine:
    problems.append("built for ELF machine %d, expected %d" % (e_machine, machine))
if e_type != 2:
    problems.append("ELF type %d, expected 2 (a fixed-address executable)" % e_type)
e_phoff, = struct.unpack_from("<Q", data, 32)
e_phentsize, e_phnum = struct.unpack_from("<HH", data, 54)
for i in range(e_phnum):
    p_type, = struct.unpack_from("<I", data, e_phoff + i * e_phentsize)
    if p_type == 3:
        problems.append("asks for a dynamic loader (PT_INTERP)")
    if p_type == 2:
        problems.append("has a dynamic section (PT_DYNAMIC)")
if version.encode() not in data:
    problems.append("the version text %s is not in the binary" % version)
if problems:
    sys.exit("; ".join(problems))
PY
  ) 2>"$T/err"; then
    echo "ok   $bin: $ARCH, static, holds version $VERSION"
  else
    echo "FAIL $bin: $(cat "$T/err") $out"
    failures=$((failures + 1))
  fi
done

if [ "$failures" -ne 0 ]; then
  echo "$failures check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
