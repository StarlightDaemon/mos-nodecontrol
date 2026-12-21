"""Prepare a portable directory-backed LXC definition from typed node-local facts."""
import hashlib
import json
import os
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from runtime import CHANGED, Refusal, Tree, canonical, check_lxc_network, private_file, require, run, write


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

# MOS keeps a container's description and web-UI link as comment lines in its
# config (`#container_description=`, `#container_webui=`; mos-api
# src/services/lxc.service.js, docs/mos-platform-notes.md). LXC ignores them;
# they cross so that MOS on the destination shows the same text and link.
# `#container_order` (the list position on the source) does not: it means
# nothing among another server's containers, and MOS lists a container
# without it last, by name. One line of printable text, at most 256 characters,
# so the placement message stays small. Besides ASCII control characters, the
# C1 controls and U+2028/U+2029 are refused: Python's splitlines() (read_fields,
# on a later move from the destination) breaks a line at them, so a note must
# never hold one, or its tail could be read as a setting.
NOTE_TEXT = r"[^\x00-\x1f\x7f-\x9f\u2028\u2029]{1,256}"
# MOS opens the web link with window.open (mos-frontend src/views/lxc.vue,
# showWebui), so only an http:// or https:// address is carried: any other
# scheme could run script in MOS's page on the destination. URL characters
# only; MOS's [ADDRESS] placeholder fits. agent/internal/control/plan.go
# webLink holds the same pattern.
WEB_LINK = r"https?://[A-Za-z0-9\[\]._~:/?#@!$&'()*+,;=%-]{1,248}"
NOTES = {
    "#container_description": NOTE_TEXT,
    "#container_webui": WEB_LINK,
}


def carried_notes(fields):
    """The fields with every note that does not fit NOTES left out: a note is
    only a label, never a reason to refuse a move (a destination drops what a
    source sent that it would not carry itself)."""
    return {k: v for k, v in fields.items()
            if k not in NOTES or (isinstance(v, str) and re.fullmatch(NOTES[k], v) and v == v.strip())}


def validate(fields):
    allowed = {**FIELDS, **NOTES}
    require(isinstance(fields, dict) and all(k in allowed and isinstance(v, str) and
            re.fullmatch(allowed[k], v) and v == v.strip() for k, v in fields.items()), "unsupported portable LXC setting")
    require(all(k in fields for k in ("lxc.include", "lxc.net.0.type", "lxc.net.0.hwaddr", "lxc.net.0.link")),
            "the container needs a standard include, one veth or macvlan interface and a fixed MAC")
    require("lxc.net.0.macvlan.mode" not in fields or fields["lxc.net.0.type"] == "macvlan",
            "macvlan mode requires a macvlan interface")
    return fields


def read_fields(definition, name, root, gate, reviewed_definition=None):
    """`definition` is read through the held container folder; `root` is that folder's
    rootfs entry, so a config naming another container's rootfs is refused."""
    fields, notes, seen = {}, {}, set()
    raw = private_file(definition)
    if reviewed_definition is not None:
        require(hashlib.sha256(raw).hexdigest() == reviewed_definition,
                "the reviewed LXC configuration changed. Choose Plan the move again")
    for line in raw.decode().splitlines():
        note = re.fullmatch(r"(#container_(?:description|webui))=(.*)", line)
        if note and note[1] not in seen:
            # MOS reads the first such line, trimmed. A note that does not fit
            # NOTES is left behind: it is only a label, never a reason to refuse.
            seen.add(note[1])
            value = note[2].strip()
            if re.fullmatch(NOTES[note[1]], value):
                notes[note[1]] = value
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
    validate(fields)
    return {**fields, **notes}


def without_notes(raw):
    """A saved template's lines with its MOS note lines left out. Only a line
    written the way provision writes a note (`#key=value`, the key in NOTES
    and the value valid for it) counts as a note; any other line, comment or
    not, stays and is compared."""
    kept = []
    for line in raw.decode(errors="surrogateescape").split("\n"):
        key, sep, value = line.partition("=")
        if not (sep and key in NOTES and re.fullmatch(NOTES[key], value) and value == value.strip()):
            kept.append(line)
    return "\n".join(kept)


def differing_settings(saved, data):
    """The kind of setting lines that differ, by name only (never a value):
    the plan and the refusal say which ones, so the operator knows what changed."""
    def lines(raw):
        return {line for line in without_notes(raw).split("\n") if line}
    names = sorted({line.partition("=")[0].strip() for line in lines(saved) ^ lines(data)})
    names = [n for n in names if re.fullmatch(r"#?[a-z0-9._-]{1,64}", n)]
    if not names:
        return ""
    return "setting lines that differ: " + ", ".join(names) + "; "


def lxc_order(key):
    """LXC reads a config top to bottom. `lxc.net.N.type` starts network device
    N and must come before that device's other keys (a macvlan `link` written
    earlier is lost and the start fails). The include goes first so the
    container's own settings follow the host defaults. The rest is sorted, so
    both servers write the same bytes. MOS's comment lines go above it all."""
    if key in NOTES:
        return (-1, key, False, "")
    if key == "lxc.include":
        return (0, "", False, "")
    device = re.fullmatch(r"(lxc\.net\.\d+\.)(.+)", key)
    if device:
        return (1, device[1], device[2] != "type", device[2])
    return (1, key, False, "")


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
    pool, state = canonical(q["pool"]), canonical(q["state"])
    require(run(["findmnt", "-n", "-o", "FSTYPE", "--mountpoint", str(pool)], capture=True) == "ext4",
            "migration requires a mounted ext4 pool")
    native = Path(run(["lxc-config", "lxc.lxcpath"], capture=True)).resolve(strict=True)
    base = pool_base(pool)
    name, uid = q["name"], q["id"]
    require(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}", name) and re.fullmatch(r"[a-f0-9-]{36}", uid), "invalid workload identity")
    require(not state.is_relative_to(pool) or state.is_relative_to(pool / ".mos-nodecontrol"),
            "the state folder on a pool must be inside the plugin's folder")
    # Every folder is opened by descriptor and checked by what was opened (D-044).
    tree = Tree(pool, [base])
    state_tree = tree.state_tree(state, q.get("state_pool"))
    held_base = tree.open(base)
    require(held_base.resolves(native), "LXC storage is outside the selected pool")
    directory = base / name
    root, definition = directory / "rootfs", directory / "config"
    template = state / "templates" / (uid + ".conf")
    source = q["side"] == "source"
    if source:
        container = tree.open(directory)
        fields = read_fields(container.io / "config", name, container.io / "rootfs", state / "authority" / (uid + ".hook"),
                             q.get("reviewed_definition"))
    else:
        fields = validate(carried_notes(q["fields"]) if isinstance(q["fields"], dict) else q["fields"])
    check_lxc_network(fields)
    if not source:
        try:
            os.mkdir(name, 0o700, dir_fd=held_base.fd)
        except FileExistsError:
            pass
        container = tree.open(directory)
        require(not os.path.lexists(container.io / "rootfs") and not os.path.lexists(container.io / "config"),
                "destination name is occupied")
        require(not os.listdir(container.fd), "destination container directory has existing content")
    held_templates = state_tree.open(template.parent, create=state.is_relative_to(state_tree.pool))
    # MOS matches its comment lines as `#key=value`, with no space before "=".
    text = "".join(f"{key}={value}\n" if key in NOTES else f"{key} = {value}\n"
                   for key, value in sorted(fields.items(), key=lambda item: lxc_order(item[0])))
    text += f"lxc.rootfs.path = dir:{root}\nlxc.uts.name = {name}\n"
    data = text.encode()
    held_template = held_templates.io / template.name
    if held_template.exists():
        saved = private_file(held_template)
        if saved != data:
            # MOS rewrites a container's description and web link as the
            # operator edits them (OL-067). Those note lines are labels only,
            # so a saved template that differs from this one in its notes alone
            # takes the current notes, already validated above exactly as when
            # they first crossed. Any other difference still refuses.
            require(without_notes(saved) == without_notes(data), "existing template differs; " + differing_settings(saved, data)
                    + "inspect the original preparation")
            write(held_template, data, replace=True)
    else:
        write(held_template, data)
    # The names returned are the ones the runtime opens again and checks; they must
    # still reach what was checked here.
    require(container.resolves(directory) and container.resolves(native / name), CHANGED)
    return {"definition": str(definition), "data": str(root), "template": str(template), "fields": fields}


if __name__ == "__main__":
    try:
        print(json.dumps(provision(json.load(sys.stdin))))
    except Refusal as exc:
        sys.exit(str(exc))
    except (OSError, ValueError, KeyError):
        sys.exit("LXC preparation failed. Check the container name, storage mount and local configuration.")
