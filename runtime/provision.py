"""Prepare a portable directory-backed LXC definition from typed node-local facts."""
import json
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from runtime import Refusal, check_lxc_network, private_file, require, run, trusted_parent, write


# Only these data fields cross nodes. Rebuild paths and the ownership hook locally.
FIELDS = {
    "lxc.arch": r"(?:linux64|linux32|amd64|x86_64|aarch64|arm64|i686)",
    "lxc.include": r"/usr/share/lxc/config/common\.conf",
    "lxc.net.0.type": r"(?:veth|macvlan)",
    "lxc.net.0.macvlan.mode": r"(?:bridge|private|vepa)",
    "lxc.net.0.flags": r"up",
    "lxc.net.0.link": r"[a-zA-Z0-9_.-]{1,15}",
    "lxc.net.0.name": r"[a-zA-Z0-9_.-]{1,15}",
    "lxc.net.0.hwaddr": r"(?:[a-fA-F0-9]{2}:){5}[a-fA-F0-9]{2}",
    "lxc.tty.max": r"[0-9]{1,3}",
    "lxc.pty.max": r"[0-9]{1,4}",
    "lxc.start.auto": r"[01]",
    "lxc.start.delay": r"[0-9]{1,3}",
    "lxc.start.order": r"[0-9]{1,3}",
    "lxc.cgroup2.memory.max": r"[1-9][0-9]{0,14}[KMG]?",
    "lxc.cgroup2.memory.swap.max": r"[0-9]{1,15}[KMG]?",
}


def validate(fields):
    require(isinstance(fields, dict) and all(k in FIELDS and isinstance(v, str) and
            re.fullmatch(FIELDS[k], v) for k, v in fields.items()), "unsupported portable LXC setting")
    require(all(k in fields for k in ("lxc.include", "lxc.net.0.type", "lxc.net.0.hwaddr", "lxc.net.0.link")),
            "the container needs a standard include, one veth or macvlan interface and a fixed MAC")
    require("lxc.net.0.macvlan.mode" not in fields or fields["lxc.net.0.type"] == "macvlan",
            "macvlan mode requires a macvlan interface")
    return fields


def read_fields(definition, name, root, gate):
    fields = {}
    for line in private_file(definition).decode().splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        key, sep, value = line.partition("=")
        key, value = key.strip(), value.strip()
        require(sep and key not in fields, "unsupported duplicate or multiline LXC setting")
        fields[key] = value
    backing = fields.pop("lxc.rootfs.path", "").removeprefix("dir:")
    require(Path(backing).is_absolute() and Path(backing).samefile(root), "source must use the selected directory rootfs")
    require(fields.pop("lxc.uts.name", name) == name, "container hostname differs from its MOS name")
    require(fields.pop("lxc.hook.pre-start", str(gate)) == str(gate), "custom container hook requires manual review")
    return validate(fields)


def pool_base(pool):
    base = Path(run(["lxc-config", "lxc.lxcpath"], capture=True)).resolve(strict=True)
    if base.is_relative_to(pool):
        return base
    def mount(path):
        return json.loads(run(["findmnt", "-J", "-o", "TARGET,FSROOT", "-T", str(path)], capture=True))["filesystems"][0]
    src, dst = mount(base), mount(pool)
    subpath = (Path(src["fsroot"]) / base.relative_to(src["target"])).relative_to(dst["fsroot"])
    result = (pool / subpath).resolve(strict=True)
    require(result.is_relative_to(pool) and result.samefile(base), "LXC storage is outside the selected pool")
    return result


def provision(q):
    pool, state = Path(q["pool"]), Path(q["state"])
    require(run(["findmnt", "-n", "-o", "FSTYPE", "--mountpoint", str(pool)], capture=True) == "ext4",
            "migration requires a mounted ext4 pool")
    base = pool_base(pool)
    name, uid = q["name"], q["id"]
    require(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}", name) and re.fullmatch(r"[a-f0-9-]{36}", uid), "invalid workload identity")
    directory = base / name
    trusted_parent(directory)
    root, definition = directory / "rootfs", directory / "config"
    template = state / "templates" / (uid + ".conf")
    source = q["side"] == "source"
    if source:
        trusted_parent(definition)
        fields = read_fields(definition, name, root, state / "authority" / (uid + ".hook"))
    else:
        fields = validate(q["fields"])
    check_lxc_network(fields)
    if not source:
        require(not root.exists() and not definition.exists(), "destination name is occupied")
        directory.mkdir(mode=0o700, exist_ok=True)
        trusted_parent(definition)
        require(not any(directory.iterdir()), "destination container directory has existing content")
    template.parent.mkdir(mode=0o700, exist_ok=True)
    trusted_parent(template)
    text = "".join(f"{key} = {value}\n" for key, value in sorted(fields.items()))
    text += f"lxc.rootfs.path = dir:{root}\nlxc.uts.name = {name}\n"
    data = text.encode()
    if template.exists():
        require(private_file(template) == data, "existing template differs; inspect the original preparation")
    else:
        write(template, data)
    return {"definition": str(definition), "data": str(root), "template": str(template), "fields": fields}


if __name__ == "__main__":
    try:
        print(json.dumps(provision(json.load(sys.stdin))))
    except Refusal as exc:
        sys.exit(str(exc))
    except (OSError, ValueError, KeyError):
        sys.exit("LXC preparation failed. Check the container name, storage mount and local configuration.")
