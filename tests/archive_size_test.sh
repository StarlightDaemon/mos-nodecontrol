#!/bin/bash
# Release-size check (OL-018). MOS installs a plugin from GitHub's source
# archive of the release tag and refuses one of 10 MB or more
# (docs/mos-platform-notes.md). This fails well before that: when the files
# that are or would be committed, packed the way that archive is (tar, gzip),
# pass half of MOS's limit. It reads the working tree, so a large file is
# caught before it is committed.
#
#   NC_ARCHIVE_LIMIT   limit in bytes (default 5242880, 5 MiB)
set -uo pipefail
# shellcheck source=tests/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
cd "$ROOT" || exit 2

limit=${NC_ARCHIVE_LIMIT:-5242880}
count=$(git ls-files -z --cached --others --exclude-standard | tr -cd '\0' | wc -c)
[ "$count" -gt 0 ] || { echo "no files to measure (is this a Git work tree?)" >&2; exit 2; }
# Files deleted in the working tree but still in the index are skipped.
size=$(git ls-files -z --cached --others --exclude-standard |
  while IFS= read -r -d '' f; do [ -e "$f" ] && printf '%s\0' "$f"; done |
  tar --null --no-recursion -T - -cf - | gzip -6 | wc -c)

if [ "$size" -le "$limit" ]; then
  pass "source archive is $size bytes packed ($count files); the limit here is $limit, MOS refuses 10 MB"
else
  fail "source archive is $size bytes packed; the limit here is $limit (half of MOS's 10 MB). Largest files:"
  git ls-files -z --cached --others --exclude-standard | xargs -0 -r du -k 2>/dev/null | sort -rn | head -5 >&2
fi
finish
