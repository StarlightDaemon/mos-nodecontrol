#!/usr/bin/env python3
"""Keeps the list of supported MOS versions the same in every place (OL-038).

The list is the one line in SUPPORTED_MOS at the repository root, as
"<version>-<channel>" entries separated by spaces. Four files must name the
same versions, because each is used where the others are not there: the
hooks (functions), the agent (agent/internal/mos/mos.go), the diagnostic tool
(tools/preflight.sh) and the side-load installer
(packaging/windows/install.sh.in).

  supported-mos.py check [--root DIR]   fail when a file differs from the list
  supported-mos.py write [--root DIR]   rewrite the lines in the four files

Nothing here decides which versions are safe. Adding a version is a release
decision; see docs/COMPATIBILITY.md, "Adding a MOS version".
"""
import re
import sys
from pathlib import Path

ENTRY = re.compile(r"^[0-9]+\.[0-9]+\.[0-9]+-[a-z]+$")


def words(items):
    """A, B and C."""
    if len(items) == 1:
        return items[0]
    return ", ".join(items[:-1]) + " and " + items[-1]


def read_list(root):
    text = (root / "SUPPORTED_MOS").read_text()
    lines = [line for line in text.splitlines() if line.strip()]
    if len(lines) != 1:
        raise SystemExit("SUPPORTED_MOS must have exactly one line")
    entries = lines[0].split()
    if not entries or len(set(entries)) != len(entries):
        raise SystemExit("SUPPORTED_MOS is empty or names a version twice")
    for entry in entries:
        if not ENTRY.match(entry):
            raise SystemExit(f"SUPPORTED_MOS: {entry!r} is not <X.Y.Z>-<channel>")
    return entries


def jq_test(entries):
    """The installer's jq expression: the nested or flat layout with a
    separate channel, or a version that already carries the channel."""
    by_channel = {}
    for entry in entries:
        version, channel = entry.rsplit("-", 1)
        by_channel.setdefault(channel, []).append(version)
    split = []
    for channel, versions in by_channel.items():
        alternatives = " or ".join(f'.version=="{v}"' for v in versions)
        split.append(f'(({alternatives}) and (.channel | split(".")[0])=="{channel}")')
    whole = [f'.version=="{entry}"' for entry in entries]
    return "(.mos // .) | " + " or ".join(split + whole)


# (file, pattern of the one line, what the line must be)
def rules(entries):
    go_list = ", ".join(f'"{e}"' for e in entries)
    return [
        ("functions",
         r"^nodecontrol_supported_mos\(\) \{.*$",
         'nodecontrol_supported_mos() { echo "${NODECONTROL_SUPPORTED_MOS:-' + " ".join(entries) + '}"; }'),
        ("agent/internal/mos/mos.go",
         r"^var supportedVersions = .*$",
         "var supportedVersions = []string{" + go_list + "}"),
        ("tools/preflight.sh",
         r"^    [0-9][^)]*\) pass \"MOS \$mos\" ;;$",
         "    " + "|".join(entries) + ') pass "MOS $mos" ;;'),
        ("tools/preflight.sh",
         r"^    \*\) +fail \"MOS \$mos: this version of MOS NodeControl supports .* only\" ;;$",
         '    *)            fail "MOS $mos: this version of MOS NodeControl supports ' + words(entries) + ' only" ;;'),
        ("packaging/windows/install.sh.in",
         r"^jq -e '.*' /etc/mos-release\.json >/dev/null \|\| \{ echo 'This package supports MOS .*\.'; exit 1; \}$",
         "jq -e '" + jq_test(entries) + "' /etc/mos-release.json >/dev/null || { echo 'This package supports MOS "
         + words(entries) + ".'; exit 1; }"),
    ]


def main(argv):
    if len(argv) < 2 or argv[1] not in ("check", "write"):
        raise SystemExit(__doc__)
    root = Path(__file__).resolve().parent.parent
    if "--root" in argv:
        root = Path(argv[argv.index("--root") + 1])
    entries = read_list(root)
    wrong = []
    for name, pattern, want in rules(entries):
        path = root / name
        lines = path.read_text().split("\n")
        hits = [i for i, line in enumerate(lines) if re.match(pattern, line)]
        if len(hits) != 1:
            raise SystemExit(f"{name}: expected one line like /{pattern}/, found {len(hits)}")
        if lines[hits[0]] == want:
            continue
        if argv[1] == "check":
            wrong.append(f"{name}:{hits[0] + 1}\n    has   {lines[hits[0]]}\n    want  {want}")
        else:
            lines[hits[0]] = want
            path.write_text("\n".join(lines))
            print(f"updated {name}")
    if wrong:
        print("The supported MOS versions differ from SUPPORTED_MOS (" + " ".join(entries) + "):")
        print("\n".join(wrong))
        print("Run `make supported-mos` to rewrite these lines, then read docs/COMPATIBILITY.md, \"Adding a MOS version\".")
        return 1
    if argv[1] == "check":
        print("ok   supported MOS versions agree in every place: " + " ".join(entries))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
