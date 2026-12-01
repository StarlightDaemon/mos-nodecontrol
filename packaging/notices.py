"""Collect distribution notices from the modules linked into the packaged binaries."""
import json
import os
from pathlib import Path
import subprocess
import sys


def include(path):
    print(path.name)
    print(path.read_text(encoding="utf-8").rstrip())
    print()


def main(binaries):
    root = Path(__file__).resolve().parents[1]
    modules = {}
    versions = set()
    for binary in binaries:
        metadata = subprocess.check_output(["go", "version", "-m", binary], text=True).splitlines()
        versions.add(metadata[0].split()[-1])
        for line in metadata[1:]:
            parts = line.split()
            if parts and parts[0] == "=>":
                raise ValueError("review replaced modules before packaging")
            if parts and parts[0] == "dep":
                modules[parts[1]] = parts[2]
    local = subprocess.check_output(["go", "list", "-mod=readonly", "-m", "-f",
                                     "{{.Path}} {{.Version}} {{.Dir}}", *sorted(modules)],
                                    cwd=root / "agent", env={**os.environ, "GOPROXY":"off"}, text=True)
    dirs = {}
    for line in local.splitlines():
        module, version, location = line.split(" ", 2)
        if modules[module] != version or not location:
            raise ValueError("module differs from the packaged binary")
        dirs[module] = Path(location)

    print("MOS NodeControl third-party notices\n")
    print("Go runtime and standard library", ", ".join(sorted(versions)))
    include(dirs["modernc.org/libc"] / "LICENSE-GO")
    for module, directory in sorted(dirs.items()):
        notices = sorted(p for p in directory.iterdir() if p.is_file() and
                         p.name.upper().startswith(("LICENSE", "COPYRIGHT", "NOTICE")))
        if not notices:
            raise ValueError(f"missing distribution notice for {module}")
        print(module, modules[module])
        for notice in notices:
            include(notice)

    # The federation plugin injects a virtual browser module into the bundle.
    # Vite records the remaining UI modules in UI-LICENSES.md.
    plugin = root / "page/node_modules/@originjs/vite-plugin-federation"
    print("@originjs/vite-plugin-federation", json.loads((plugin / "package.json").read_text())["version"])
    include(plugin / "LICENSE")


if __name__ == "__main__":
    main(sys.argv[1:])
