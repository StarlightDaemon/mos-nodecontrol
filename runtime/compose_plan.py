"""Build a restricted Compose deployment description for both MOS installations.

Only named images, a no-pull policy, published ports, restart policies, default
networking and declared persistent mounts cross the peer boundary. MOS paths
remain local.
"""
import copy
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from runtime import CHANGED, PRIVATE, Refusal, Tree, canonical, check_shared_networks, private_file, require, run, shared_network_target, shown_name, unescape


def check_keys(obj, keys):
    require(isinstance(obj, dict) and set(obj).issubset(keys),
            "stack uses a setting outside the graphical portability profile")


def identifier(value):
    require(isinstance(value, str) and re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}", value), "invalid Compose name")
    return value


def project_name(name):
    """The project name MOS's own Compose commands give the stack.

    MOS runs docker-compose in <appdata>/compose_<stack> without -p (mos-api
    src/services/dockercompose.service.js L733, L1566 to L1567), so Compose
    names the project after that folder, in lower case. MOS allows capitals in
    stack names (L263 to L275). Only names that are already lower case give the
    same project on both sides, so the plugin's -p always addresses MOS's project.
    """
    require(re.fullmatch(r"[a-z0-9][a-z0-9_-]{0,62}", name),
            "Compose stack names with capital letters or dots are not supported: MOS's Compose names the project "
            "in lower case, so the plugin and MOS would address different projects; give the stack a lower-case name in MOS")
    return "compose_" + name


TOP_LEVEL_KEY = re.compile(r"([a-z][a-z0-9_-]*|x-[A-Za-z0-9_.-]+):(?:[ \t]|$)")
TOP_LEVEL_SHAPE = ("compose.yaml's top level must be plain keys at the start of a line, with LF or CRLF line ends "
                   "(no {...} or JSON form, indented top level, ?, tags, anchors, merge keys or quoted keys there): "
                   "another form could carry a top-level name:, which MOS's Compose would use as the project name and the plugin would not")


def no_project_name(original):
    """A top-level name: would override the folder name for MOS, but not for the plugin's -p.

    YAML has many ways to write a key, so only one top-level shape is
    accepted: every line at the start of a line is a plain key other than
    name (agent/internal/control/deploy.go composeTopLevel is the same rule).
    """
    name_refusal = "a top-level name: in compose.yaml is not supported: MOS's Compose would use it as the project name and the plugin would not"
    require(not re.search(rb"(?m)^(?:\xef\xbb\xbf)?[\"']?name[\"']?[ \t]*:", original), name_refusal)
    try:
        text = original.decode("utf-8")
    except UnicodeDecodeError:
        raise Refusal(TOP_LEVEL_SHAPE)
    if text.startswith("\ufeff"):
        text = text[1:]
    require(not any(c in text for c in "\u0085\u2028\u2029\ufeff"), TOP_LEVEL_SHAPE)
    keys = 0
    for line in text.split("\n"):
        if line.endswith("\r"):
            line = line[:-1]
        require("\r" not in line, TOP_LEVEL_SHAPE)
        rest = line.lstrip(" \t")
        if not rest or rest.startswith("#"):
            continue
        if line[0] == " ":
            require(keys, TOP_LEVEL_SHAPE)
            continue
        if not keys and line.rstrip(" ") == "---":
            continue
        m = TOP_LEVEL_KEY.match(line)
        require(m, TOP_LEVEL_SHAPE)
        require(m.group(1) != "name", name_refusal)
        keys += 1


# The keys deployment() writes, at each level of its JSON (OL-080, D-088).
WRITTEN_TOP = {"services", "volumes"}
WRITTEN_SERVICE = {"image", "restart", "ports", "volumes", "pull_policy"}
WRITTEN_PORT = {"mode", "target", "published", "protocol", "host_ip"}
WRITTEN_MOUNT = {"type", "source", "target", "read_only", "bind"}


def supported_pull_policy(service):
    # Keep the implicit policy of existing projects. Never accept an
    # explicit instruction to download or rebuild an image during a move.
    return "pull_policy" not in service or service["pull_policy"] == "never"


def plugin_written(original):
    """True when compose.yaml is exactly a definition this plugin wrote.

    Preparation replaces the project's compose.yaml with deployment()'s JSON
    (sorted keys, two-space indent). That form is not plain YAML keys at the
    start of a line, so no_project_name refuses it, and the project could
    never move again from its new owner (lab finding F-4). It is accepted
    only when a strict JSON parse, with repeated keys refused, written back
    the way deployment() writes it, gives the same bytes, and every level
    holds only the keys deployment() writes. Quoted keys would otherwise get
    past the text checks for name, environment, include and build.
    """
    def unique(pairs):
        keys = [k for k, _ in pairs]
        require(len(keys) == len(set(keys)), TOP_LEVEL_SHAPE)
        return dict(pairs)
    try:
        doc = json.loads(original.decode("utf-8"), object_pairs_hook=unique)
    except (UnicodeDecodeError, ValueError):
        return False
    if not isinstance(doc, dict) or (json.dumps(doc, sort_keys=True, indent=2) + "\n").encode() != original:
        return False
    services, volumes = doc.get("services"), doc.get("volumes")
    if set(doc) != WRITTEN_TOP or not isinstance(services, dict) or not isinstance(volumes, dict):
        return False
    if not all(v == {} for v in volumes.values()):
        return False
    for service in services.values():
        if not isinstance(service, dict) or not set(service) <= WRITTEN_SERVICE or "image" not in service:
            return False
        if not supported_pull_policy(service):
            return False
        for port in service.get("ports", []):
            if not isinstance(port, dict) or not set(port) <= WRITTEN_PORT:
                return False
        for mount in service.get("volumes", []):
            if not isinstance(mount, dict) or not set(mount) <= WRITTEN_MOUNT:
                return False
            if "bind" in mount and mount["bind"] != {"create_host_path": False}:
                return False
    return True


def safe_relative(value):
    require(isinstance(value, str) and len(value) <= 512, "invalid bind mapping")
    path = PurePosixPath(value)
    require(not path.is_absolute() and ".." not in path.parts and
            all(re.fullmatch(r"[a-zA-Z0-9_.-]+", part) for part in path.parts), "invalid portable bind directory")
    return str(path)


def portable_target(value):
    require(isinstance(value, str) and value.startswith("/") and value != "/" and
            str(PurePosixPath(value)) == value and value != "/run/nodecontrol.permit", "invalid container mount target")
    safe_relative(value[1:])
    return value


def project_spec(model, data, permit, name):
    check_keys(model, {"name", "services", "networks", "volumes"})
    networks = model.get("networks", {})
    require(set(networks) <= {"default"} and set(networks.get("default") or {}) <= {"name"}
            and (networks.get("default") or {}).get("name", "compose_"+name+"_default") == "compose_"+name+"_default",
            "custom networks need separate mapping")
    out = {"services": {}, "volumes": []}
    for k, v in model.get("volumes", {}).items():
        identifier(k)
        check_keys(v or {}, {"name", "driver"})
        require((v or {}).get("name", "compose_"+name+"_"+k) == "compose_"+name+"_"+k and
                (v or {}).get("driver", "local") == "local", "only project-owned local named volumes are portable")
        out["volumes"].append(k)
    for k, original in model["services"].items():
        svc = copy.deepcopy(original)
        identifier(k)
        # Another container's network (OL-066, D-050): refused with both names,
        # also for a service of the same project, since the pair is not moved
        # as one in this version.
        target = shared_network_target(svc.get("network_mode"))
        require(target is None, f"container {k} in this project uses the network of {shown_name(target or '')}; "
                "a container that shares another container's network cannot be moved without it")
        check_keys(svc, WRITTEN_SERVICE | {"networks"})
        require(supported_pull_policy(svc), "only pull_policy: never is supported for a move")
        require(svc.pop("networks", {"default": None}) in ({"default": None}, {"default": {}}, ["default"]),
                "service requires a custom network")
        mounts = []
        for v in svc.pop("volumes", []):
            if v.get("source") == str(permit) and v.get("target") == "/run/nodecontrol.permit":
                require(v.get("type")=="bind" and v.get("read_only") and not v.get("bind",{}).get("create_host_path"),
                        "existing permission mount is invalid")
                continue
            common = {"type": v["type"], "target": portable_target(v["target"]), "read_only": v.get("read_only", False)}
            if v["type"] == "volume":
                check_keys(v, {"type", "source", "target", "read_only", "volume"})
                require(not v.get("volume") and v.get("source") in out["volumes"], "unmanaged or anonymous volume")
                common["source"] = v["source"]
            else:
                check_keys(v, {"type", "source", "target", "read_only", "bind"})
                check_keys(v.get("bind") or {}, {"create_host_path"})
                path = Path(v["source"])
                require(path.is_relative_to(data) and path.is_dir() and path.resolve() == path,
                        "every bind directory must be under the selected data directory")
                common["source"] = safe_relative(str(path.relative_to(data)))
            mounts.append(common)
        svc["volumes"] = mounts
        out["services"][k] = svc
    return out


def deployment(spec, data, permit, inspect_image):
    check_keys(spec, {"services","volumes"})
    volumes = spec.get("volumes")
    require(isinstance(volumes, list) and len(volumes)<=256, "invalid volume inventory")
    doc = {"volumes": {identifier(v): {} for v in volumes}, "services": {}}
    services=spec.get("services")
    require(isinstance(services,dict) and 0<len(services)<=32,"invalid Compose services")
    persistent=False
    for name, row in services.items():
        identifier(name)
        check_keys(row, WRITTEN_SERVICE)
        require(supported_pull_policy(row), "only pull_policy: never is supported for a move")
        image=row["image"]
        require(isinstance(image,str) and len(image)<=255 and re.fullmatch(r"[a-z0-9][a-z0-9._/:-]*@sha256:[a-f0-9]{64}",image),
                "graphical preparation requires available images pinned by registry digest")
        inspect_image(image)
        service={"image":image}
        if "pull_policy" in row:
            service["pull_policy"] = "never"
        if "restart" in row:
            require(row["restart"] in ("always","unless-stopped","no","on-failure"),"unsupported restart policy")
            service["restart"]=row["restart"]
        if "ports" in row:
            require(isinstance(row["ports"],list) and len(row["ports"])<=128,"invalid port list")
            for port in row["ports"]:
                check_keys(port,{"mode","target","published","protocol","host_ip"})
                require(isinstance(port.get("target"),int) and 1<=port["target"]<=65535 and
                        str(port.get("published","")).isdigit() and 1<=int(port["published"])<=65535 and
                        port.get("protocol","tcp") in ("tcp","udp") and port.get("mode","ingress") in ("host","ingress")
                        and port.get("host_ip","") in ("","127.0.0.1","0.0.0.0","::1","::"),"unsupported port mapping")
            service["ports"]=row["ports"]
        service["volumes"]=[]
        for mount in row["volumes"]:
            check_keys(mount,{"type","source","target","read_only"})
            persistent=True
            obj={"type":mount["type"],"target":portable_target(mount["target"]),"read_only":mount["read_only"]}
            require(isinstance(obj["read_only"],bool),"invalid bind access")
            if obj["type"]=="volume":
                require(mount["source"] in volumes,"unknown named volume")
                obj["source"]=mount["source"]
            else:
                require(obj["type"]=="bind","unsupported mount type")
                obj.update(source=str(data / safe_relative(mount["source"])),bind={"create_host_path":False})
            service["volumes"].append(obj)
        service["volumes"].append(dict(type="bind",source=str(permit),target="/run/nodecontrol.permit",
                                       read_only=True,bind={"create_host_path":False}))
        doc["services"][name]=service
    require(persistent,"stack has no declared persistent data")
    return json.dumps(doc,sort_keys=True,indent=2)+"\n"


def suggest_data(model, pool, appdata, permit):
    """Only the exact directory, never a guessed parent of separate mounts."""
    manual = "enter a dedicated folder in the Bind data folder field and plan again"
    paths = set()
    for service in model["services"].values():
        for mount in service.get("volumes", []):
            if mount["type"] != "bind" or mount.get("source") == str(permit):
                continue
            require(not mount.get("read_only"), manual)
            paths.add(mount["source"])
    if not paths:
        return None
    require(len(paths) == 1, manual)
    source, = paths
    path = Path(source)
    require(path.is_relative_to(pool) and path != pool and not path.is_relative_to(appdata)
            and not appdata.is_relative_to(path), manual)
    relative = path.relative_to(pool)
    require(relative.parts[0] not in (PRIVATE, "nodecontrol-apps", "docker", "lxc") and str(path) == source, manual)
    safe_relative(str(relative))
    return path


def check_bind_mounts(pool, data):
    # A pathname below a pool may lead to a different filesystem or a
    # second view of the same files. Check before sizing or redeployment.
    for line in Path("/proc/self/mountinfo").read_text().splitlines():
        mount = Path(unescape(line.split()[4]))
        if mount != pool and mount.is_relative_to(pool):
            require(not mount.is_relative_to(data) and not data.is_relative_to(mount),
                    "nested or independently mounted data refused")


def check_bind_users(data, spec, members, inspected, discover):
    """Verify a suggestion against running services. Include stopped outsiders."""
    pending = {(name, m["target"]) for name, service in spec["services"].items()
               for m in service["volumes"] if m["type"] == "bind"} if discover else set()
    for obj in inspected:
        if obj["Id"] in members:
            if pending and obj["State"]["Running"]:
                service = obj["Config"]["Labels"].get("com.docker.compose.service")
                for m in obj["Mounts"]:
                    if m["Type"] == "bind" and m["Source"] == str(data) and m["RW"]:
                        pending.discard((service, m["Destination"]))
            continue
        for mount in obj["Mounts"]:
            if mount["Type"] not in ("bind", "volume"):
                continue
            source = mount["Source"]
            if mount["Type"] == "volume":
                volume = json.loads(run(["docker", "volume", "inspect", mount["Name"]], capture=True))[0]
                source = (volume.get("Options") or {}).get("device") or source
            path = Path(source).resolve()
            require(not path.is_relative_to(data) and not data.is_relative_to(path),
                    "another container shares workload data")
    require(not pending, "the running project does not confirm the bind folder in its Compose file")


def verify_local_image(image):
    """Report a missing prerequisite without including the registry or native output."""
    try:
        run(["docker", "image", "inspect", image])
    except (Refusal, OSError, subprocess.TimeoutExpired):
        raise Refusal("a pinned image could not be verified locally. Check Docker and make the exact image digest available on both servers before planning again") from None


def plan(q):
    name, uid=identifier(q["name"]),q["id"]
    project_name(name)
    require(re.fullmatch(r"[a-f0-9-]{36}",uid),"invalid workload")
    pool=canonical(q["pool"])
    require(run(["findmnt","-n","-o","FSTYPE","--mountpoint",str(pool)],capture=True)=="ext4","mounted ext4 pool required")
    appdata=canonical(q["appdata"])
    appdir=appdata/("compose_"+name)
    definition=appdir/"compose.yaml"
    require(appdata.is_relative_to(pool) and appdata!=pool and appdir.resolve()==appdir,"Docker AppData must be on the selected pool")
    # MOS's AppData folder is a base: names inside it are believed only once opened and checked (D-044).
    tree=Tree(pool,[appdata])
    held_appdata=tree.open(appdata)
    try:
        held_appdir=tree.open(appdir)
    except FileNotFoundError:
        # On the destination MOS registers the project folder after this plan.
        require(q["side"]!="source","the MOS Compose working directory is missing")
        held_appdir=None
    permit=pool/PRIVATE/"transfers"/(uid+".permit")
    state=Path(q["state"])
    default=pool/"nodecontrol-apps"/uid
    require(held_appdir is None or not os.path.lexists(held_appdir.io/".env"),"stacks using environment files require separate handling")
    template=state/"templates"/(uid+".yaml")
    if q["side"]=="source":
        original=private_file(held_appdir.io/"compose.yaml")
        if not plugin_written(original):
            no_project_name(original)
        require(len(original)<=65536 and b"$" not in original and not re.search(
            rb"(?im)^\s*(?:include|extends|env_file|environment|secrets|configs|build)\s*:",original),
            "variable expansion, build inputs and environment settings require separate handling")
        import hashlib
        require(hashlib.sha256(original).hexdigest()==q["digest"],"MOS and its working Compose file differ")
        tool=["docker-compose"] if shutil.which("docker-compose") else ["docker","compose"]
        model=json.loads(run([*tool,"--env-file","/dev/null","--project-directory",str(appdir),"-p","compose_"+name,
                              "-f",str(definition),"config","--no-interpolate","--format","json"],capture=True))
    data=(pool/safe_relative(q["data"])) if q.get("data") else default
    discover=q["side"]=="source" and q.get("discover") and not q.get("data")
    if discover:
        data=suggest_data(model, pool, appdata, permit) or default
    require(data!=pool and data.resolve()==data and not any(data.is_relative_to(x) or x.is_relative_to(data)
            for x in (appdir,state,pool/PRIVATE)), "select a dedicated application data directory")
    ancestor = data
    while not ancestor.parent.exists():
        ancestor = ancestor.parent
    held_ancestor=tree.open(ancestor.parent)
    data_io=held_ancestor.io/ancestor.name if ancestor==data else None
    if q["side"]=="source":
        spec=project_spec(model,data,permit,name)
        # A container outside the project that uses a project container's
        # network would lose it (OL-066, D-050).
        project="compose_"+name
        members=run(["docker","ps","-aq","--no-trunc","--filter","label=com.docker.compose.project="+project],capture=True).splitlines()
        inspected=[json.loads(run(["docker","inspect",cid],capture=True))[0]
                   for cid in run(["docker","ps","-aq","--no-trunc"],capture=True).splitlines()]
        check_shared_networks({o.get("Id",""):o.get("Name","") for o in inspected if o.get("Id") in members},inspected)
        for svc in spec["services"].values():
            image=svc["image"]
            require(isinstance(image,str) and re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._/@:-]{0,254}",image),"invalid source image")
            if "@sha256:" not in image:
                digests=json.loads(run(["docker","image","inspect","--format","{{json .RepoDigests}}",image],capture=True))
                require(digests and len(digests)==1,"pin the image to an unambiguous registry digest in MOS")
                svc["image"]=digests[0]
        binds=[data/m["source"] for s in spec["services"].values() for m in s["volumes"] if m["type"]=="bind"]
        # project_spec has already required every bind folder under data:
        # the exact suggestion, the selected folder or the saved mapping.
        if binds:
            check_bind_mounts(pool, data)
            check_bind_users(data, spec, members, inspected, discover)
            require(data_io is not None and data_io.is_dir() and not data_io.is_symlink() and all(
                any(path==data or path.is_relative_to(data/entry.name) for path in binds) for entry in data_io.iterdir()),
                "select a dedicated data root containing only the mapped directories")
        else:
            require(not q.get("data") or data==default,"leave the bind directory empty for named-volume-only projects")
    else:
        spec=q["spec"]
        try:
            permit_present=os.path.lexists(tree.entry(permit))
        except FileNotFoundError:
            permit_present=False
        require(not permit_present and (data_io is None or not os.path.lexists(data_io)),
                "destination permission or data already exists")
    yaml=deployment(spec,data,permit,verify_local_image)
    require((held_appdir.resolves(appdir) if held_appdir else held_appdata.resolves(appdata)) and held_ancestor.resolves(ancestor.parent),CHANGED)
    return {"spec":spec,"yaml":yaml,"data":str(data),"definition":str(definition),"template":str(template)}


if __name__=="__main__":
    try:
        print(json.dumps(plan(json.load(sys.stdin))))
    except Refusal as exc:
        sys.exit(str(exc))
    except (OSError,ValueError,KeyError,TypeError):
        sys.exit("Compose preparation failed. Verify the MOS working directory, images and data mapping.")
