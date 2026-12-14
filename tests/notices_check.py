"""Check the third-party notices in an unpacked package against the reviewed list.

Usage: notices_check.py <dependencies.txt> <THIRD-PARTY-NOTICES.txt> <UI-LICENSES.md> <binary>...

Fails when a module linked into a packaged binary, or bundled into the page,
is not on the reviewed list (packaging/dependencies.txt), when a listed module
is no longer shipped, when a Go module's line or the Go version is missing
from the notices, or when the page's licence file names another licence than
the reviewed one.
"""
import re
import subprocess
import sys


def main(listed_path, notices_path, ui_path, binaries):
    reviewed = {"go": {}, "ui": {}}
    for line in open(listed_path, encoding="utf-8"):
        line = line.split("#", 1)[0].split()
        if not line:
            continue
        kind, module, licence = line
        reviewed[kind][module] = licence
    problems = []

    notices = open(notices_path, encoding="utf-8").read().splitlines()
    linked, go_versions = {}, set()
    for binary in binaries:
        meta = subprocess.check_output(["go", "version", "-m", binary], text=True).splitlines()
        go_versions.add(meta[0].split()[-1])
        for line in meta[1:]:
            parts = line.split()
            if parts and parts[0] == "dep":
                linked[parts[1]] = parts[2]
    for module, version in sorted(linked.items()):
        if module not in reviewed["go"]:
            problems.append(f"{module} is linked into the package but is not on the reviewed list")
        if f"{module} {version}" not in notices:
            problems.append(f"{module} {version} has no entry in THIRD-PARTY-NOTICES.txt")
    for module in sorted(set(reviewed["go"]) - set(linked)):
        problems.append(f"{module} is on the reviewed list but is not linked into the package")
    want = "Go runtime and standard library " + ", ".join(sorted(go_versions))
    if want not in notices:
        problems.append(f"THIRD-PARTY-NOTICES.txt does not say: {want}")

    bundled = dict(re.findall(r"^## (\S+) - \S+ \(([^)]+)\)$", open(ui_path, encoding="utf-8").read(), re.M))
    for module, licence in sorted(bundled.items()):
        if module not in reviewed["ui"]:
            problems.append(f"{module} is bundled into the page but is not on the reviewed list")
        elif reviewed["ui"][module] != licence:
            problems.append(f"{module}: the page's licence file says {licence}, the reviewed list says {reviewed['ui'][module]}")
    for module in sorted(set(reviewed["ui"]) - set(bundled)):
        problems.append(f"{module} is on the reviewed list but is not in UI-LICENSES.md")

    for problem in problems:
        print(problem, file=sys.stderr)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]))
