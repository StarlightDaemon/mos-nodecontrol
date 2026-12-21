"""Native operations for the private MOS NodeControl agent. Input is local profile data."""
import contextlib
import ctypes
import errno
import fcntl
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import platform
import pwd
import re
import resource
import shutil
import signal
import stat
import subprocess
import sys
import tarfile
import tempfile


class Refusal(Exception):
    pass


class ArchiveBudget(Refusal):
    pass


def require(ok, message):
    if not ok:
        raise Refusal(message)


# The only words of a command line a failure message may name, after the
# program itself: Docker's fixed sub-commands. Lab finding F-7 could not be
# traced because "docker operation failed" did not say which one.
OPERATION_WORDS = ("compose", "config", "down", "up", "volume", "network", "inspect", "create", "ls", "ps")


def operation(args):
    """The program and at most two fixed sub-command words ("docker compose down",
    "docker volume inspect"). Never an argument's value: names, paths and settings stay out."""
    return " ".join([args[0], *[word for word in args[1:] if word in OPERATION_WORDS][:2]])


def run(args, *, capture=False, timeout=180, file_limit=None):
    # Native output can include interpolated Compose settings. Only fixed
    # operation names and exit status cross the helper boundary.
    result = subprocess.run(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE if capture else subprocess.DEVNULL,
                            stderr=subprocess.DEVNULL, timeout=timeout, check=False,
                            preexec_fn=(lambda: resource.setrlimit(resource.RLIMIT_FSIZE, (file_limit, file_limit))) if file_limit else None)
    require(result.returncode == 0, f"{operation(args)} operation failed with status {result.returncode}")
    return result.stdout.decode().strip() if capture else None


def sync_dir(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def move_new(src, dst):
    # renameat2 is atomic on the approved Linux ext4 pool and never replaces.
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.renameat2(-100, os.fsencode(src), -100, os.fsencode(dst), 1) != 0:
        raise OSError(ctypes.get_errno(), "exclusive rename failed")
    sync_dir(src.parent)
    sync_dir(dst.parent)


def exchange(a, b):
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.renameat2(-100, os.fsencode(a), -100, os.fsencode(b), 2) != 0:
        raise OSError(ctypes.get_errno(), "atomic directory exchange failed")
    sync_dir(a.parent)
    sync_dir(b.parent)


def write(path, data, mode=0o600, replace=False):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as f:
        temp = Path(f.name)
        try:
            f.write(data)
            f.flush()
            os.fchmod(f.fileno(), mode)
            os.fsync(f.fileno())
            if replace:
                os.replace(temp, path)
                sync_dir(path.parent)
            else:
                move_new(temp, path)
        finally:
            temp.unlink(missing_ok=True)


def private_file(path):
    st = path.lstat()
    require(stat.S_ISREG(st.st_mode) and st.st_uid == os.geteuid() and not st.st_mode & 0o022,
            "local definition must be a regular administrator-owned file")
    return path.read_bytes()


# Folder trust (OL-061, D-044). A folder is believed only after it has been
# opened by descriptor, one component at a time from the root, without
# following links, and the opened object passed the rule for its place.
# Later work reaches it through the descriptor, not by its name.
SYSTEM_ROOT = Path("/")
PRIVATE = ".mos-nodecontrol"
OPEN_FOLDER = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
folder_stat = os.fstat  # Tests replace this to model folders owned by another identity.

LINKED = "a link or something other than a folder was found where a folder was expected"
SYSTEM = "runtime directory is writable by another identity"
NOT_MOUNTED = "the selected pool is not mounted at its folder"
MOUNT = "the pool's mount point must belong to root or MOS and not be writable by group or others"
PRIVATE_FOLDER = "the plugin's folder on the pool must belong to root with mode 700; it was not created by the plugin"
BASE = "the LXC, Docker or AppData folder on the pool must belong to root"
WORKLOAD = "a workload folder belongs to another identity or is writable by others"
CHANGED = "a workload folder changed while in use; the operation stopped"


def mos_uid():
    # MOS makes each pool's mount point owned by its own `mos` account.
    try:
        return pwd.getpwnam("mos").pw_uid
    except KeyError:
        return None


def unescape(value):
    return re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), value)


def mount_matches(fd, pool):
    """True when the open folder is the root of the mount the mount table lists at `pool`."""
    mid = None
    for line in Path(f"/proc/self/fdinfo/{fd}").read_text().splitlines():
        key, _, value = line.partition(":")
        if key == "mnt_id":
            mid = value.strip()
    for line in Path("/proc/self/mountinfo").read_text().splitlines():
        fields = line.split()
        if fields[0] == mid and Path(unescape(fields[4])) == pool:
            return True
    return False


def canonical(path):
    path = Path(path)
    require(path.is_absolute() and os.path.normpath(str(path)) == str(path), "configure canonical absolute paths")
    return path


class Folder:
    """A folder held open. `name` is the path it was checked under; `io` reaches the
    same folder from this process and from root children without resolving `name`."""

    def __init__(self, fd, name):
        self.fd, self.name = fd, name

    @property
    def io(self):
        return Path(f"/proc/{os.getpid()}/fd/{self.fd}")

    def identity(self):
        st = os.fstat(self.fd)
        return st.st_dev, st.st_ino

    def resolves(self, name):
        """True while `name` still reaches this folder (checked around native tools)."""
        try:
            st = os.stat(name)
        except OSError:
            return False
        return (st.st_dev, st.st_ino) == self.identity()


def identity_of(path):
    """(device, inode) of the entry itself; links are not followed."""
    st = os.lstat(path)
    return st.st_dev, st.st_ino


def same_entry(a, b):
    """Both names absent, or both present as the same object (links not followed)."""
    try:
        x = os.lstat(a)
    except FileNotFoundError:
        x = None
    try:
        y = os.lstat(b)
    except FileNotFoundError:
        y = None
    return (x is None and y is None) or (x is not None and y is not None and (x.st_dev, x.st_ino) == (y.st_dev, y.st_ino))


class Tree:
    """Opens folders from the root by descriptor and checks each by what was opened.

    Places and their rules:
    - outside the pool (the boot disk, the folders above the mount point): owned by
      root, not writable by group or others (the rule before OL-061);
    - the pool's mount point: the mounted pool's root, owned by root or by MOS's
      `mos` account, not writable by group or others. Its owner can rename what is
      directly below it, so nothing there is believed until opened and checked;
    - `.mos-nodecontrol` and below: owned by root, mode 700. The top folder must be
      exactly that; a folder below it that only drifted (group or other read or
      search, never write) is set back to 700;
    - a declared base (the LXC folder, the Docker folder, the Compose AppData folder):
      owned by root; group or other write accepted only here, because nothing inside
      is used without being opened and checked;
    - everything else on the pool: owned by root, not writable by others, group write
      only for group 0.
    """

    def __init__(self, pool, bases=(), *, readonly=False):
        self.readonly = readonly
        self.pool = canonical(pool)
        require(self.pool != SYSTEM_ROOT, "select a mounted pool")
        self.bases = set()
        self.held = {}
        for base in bases:
            self.base(base)

    def base(self, path):
        path = canonical(path)
        require(path.is_relative_to(self.pool) and path != self.pool and path.relative_to(self.pool).parts[0] != PRIVATE,
                "LXC and Docker folders must be on the selected pool")
        # A folder held before it is declared already passed the stricter workload rule.
        self.bases.add(path)

    def state_tree(self, state, other):
        """Pin plugin state separately if the native LXC pool differs."""
        if not other or canonical(other) == self.pool:
            return self
        root = canonical(other)
        require(state.is_relative_to(root / PRIVATE) and not root.is_relative_to(self.pool)
                and not self.pool.is_relative_to(root), "invalid separate state pool")
        tree = Tree(root, readonly=self.readonly)
        tree.open(root)
        tree.open(state)
        return tree

    def place(self, path):
        if path == self.pool:
            return "mount"
        if not path.is_relative_to(self.pool):
            return "system"
        rel = path.relative_to(self.pool).parts
        if rel[0] == PRIVATE:
            return "private"
        return "base" if path in self.bases else "workload"

    def check(self, place, path, fd):
        st = folder_stat(fd)
        mode = stat.S_IMODE(st.st_mode)
        root = st.st_uid in (0, os.geteuid())
        require(stat.S_ISDIR(st.st_mode), LINKED)
        if place == "system":
            require(root and not mode & 0o022, SYSTEM)
        elif place == "mount":
            require(mount_matches(fd, self.pool), NOT_MOUNTED)
            require((root or st.st_uid == mos_uid()) and not mode & 0o022, MOUNT)
        elif place == "private":
            require(root and not mode & 0o022, PRIVATE_FOLDER)
            if mode != 0o700:
                # Never on the top folder: its parent's owner can rename a stranger's folder in.
                require(not self.readonly and path.parent != self.pool, PRIVATE_FOLDER)
                os.fchmod(fd, 0o700)
        elif place == "base":
            require(root, BASE)
        else:
            require(root and not mode & 0o002 and (not mode & 0o020 or st.st_gid == 0), WORKLOAD)

    def open(self, path, create=False):
        """Hold the folder at `path`. `create` makes a missing plugin folder (mode 700)
        below an existing `.mos-nodecontrol/<child>`; nothing else is ever created."""
        require(not create or not self.readonly, "a preview cannot create a folder")
        path = canonical(path)
        if path in self.held:
            return self.held[path]
        require(path.is_relative_to(SYSTEM_ROOT), "configure canonical absolute paths")
        place = self.place(path)
        if path == SYSTEM_ROOT:
            fd = os.open(str(path), OPEN_FOLDER)
        else:
            parent = self.open(path.parent)
            if create:
                require(place == "private" and len(path.relative_to(self.pool).parts) > 2, "only plugin folders are created")
                try:
                    os.mkdir(path.name, 0o700, dir_fd=parent.fd)
                except FileExistsError:
                    pass
            try:
                fd = os.open(path.name, OPEN_FOLDER, dir_fd=parent.fd)
            except OSError as e:
                if e.errno in (errno.ELOOP, errno.ENOTDIR):
                    raise Refusal(LINKED) from None
                raise
        try:
            self.check(place, path, fd)
        except BaseException:
            os.close(fd)
            raise
        folder = self.held[path] = Folder(fd, path)
        return folder

    def entry(self, path):
        """The checked parent's descriptor path joined with the last name of `path`."""
        path = canonical(path)
        return self.open(path.parent).io / path.name

    @staticmethod
    def rename(src, dst, identity):
        """Exclusive rename by descriptor paths, only while `src` is the object with
        `identity` (device, inode); undone if what arrived is something else."""
        require(identity is not None and identity_of(src) == identity, CHANGED)
        move_new(src, dst)
        if identity_of(dst) != identity:
            move_new(dst, src)
            raise Refusal(CHANGED)


def lxc_macs(base):
    """Pinned MAC addresses of the containers in a held LXC folder, without following links."""
    macs = []
    for name in os.listdir(base.fd):
        try:
            sub = os.open(name, OPEN_FOLDER, dir_fd=base.fd)
        except OSError:
            continue
        try:
            fd = os.open("config", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC, dir_fd=sub)
        except OSError:
            continue
        finally:
            os.close(sub)
        with os.fdopen(fd, "rb") as f:
            if not stat.S_ISREG(os.fstat(f.fileno()).st_mode):
                continue
            text = f.read(1 << 20).decode(errors="replace")
        macs.extend(re.findall(r"^\s*lxc\.net\.\d+\.hwaddr\s*=\s*(\S+)", text, re.M))
    return macs


def restrict_archive_worker():
    # This helper is single-threaded. Run before exec so resource limits and
    # no_new_privs also apply to the native decompressor.
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(38, 1, 0, 0, 0) != 0:  # PR_SET_NO_NEW_PRIVS
        raise OSError(ctypes.get_errno(), "cannot restrict archive worker")
    resource.setrlimit(resource.RLIMIT_AS, (1024**3, 1024**3))
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    signal.alarm(10800)


def archive_worker_options():
    options = dict(cwd="/", env={"PATH": os.defpath, "LC_ALL": "C"},
                   preexec_fn=restrict_archive_worker, close_fds=True)
    if os.geteuid() == 0:
        account = pwd.getpwnam("nobody")
        require(account.pw_uid > 0 and account.pw_gid > 0, "unprivileged archive account unavailable")
        options.update(user=account.pw_uid, group=account.pw_gid, extra_groups=[])
    return options


@contextlib.contextmanager
def decoded_archive(source):
    source.seek(0)
    with subprocess.Popen(["zstd", "-qdc", "--memory=128MB"], stdin=source,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                          **archive_worker_options()) as child:
        try:
            yield child.stdout
            # GNU tar may stop reading at the end marker before zstd exits.
            while child.stdout.read(65536):
                pass
            require(child.wait() == 0, "compressed archive is incomplete")
        finally:
            child.stdout.close()
            if child.poll() is None:
                child.kill()


def validate_archive(stream_input, limit):
    require(os.geteuid() != 0 and os.getegid() != 0, "archive validator requires an unprivileged identity")

    class Reader:
        remaining = limit + 256 * 1024 * 1024

        def read(self, size):
            data = stream_input.read(min(size, self.remaining + 1))
            self.remaining -= len(data)
            if self.remaining < 0:
                raise ArchiveBudget("decompressed archive exceeds budget")
            return data

    reader = Reader()
    seen = {}
    expanded = 0
    with tarfile.open(fileobj=reader, mode="r|") as stream:
        for m in stream:
            name = PurePosixPath(m.name)
            require(not name.is_absolute() and ".." not in name.parts and name not in seen, "unsafe or duplicate archive member")
            require(all(seen.get(parent) == "dir" for parent in name.parents), "archive contains an unsafe parent")
            require(m.isdir() or m.isreg() or m.issym() or m.islnk(), "unsupported special file in archive")
            if m.islnk():
                require(seen.get(PurePosixPath(m.linkname)) == "file", "unsafe archive hard link")
            require(not any(k.lower().startswith(("gnu.volume", "schily.fflags")) for k in m.pax_headers), "unsupported archive metadata")
            expanded += m.size
            if expanded > limit:
                raise ArchiveBudget("expanded archive exceeds budget")
            require(len(seen) < 2000000, "archive exceeds approved member count")
            seen[name] = "dir" if m.isdir() else "file" if m.isreg() else "link"
    require(seen.get(PurePosixPath(".")) == "dir", "missing archive root")
    while reader.read(65536):
        pass


# The address space this helper and what it starts may use while a received
# archive is unpacked.
ARCHIVE_ADDRESS_SPACE = 1024**3


def limit_address_space():
    """Cap this helper's address space for the unpacking of a received archive.

    Everything started afterwards inherits the cap: the archive checker, the
    decompressor and tar. Preparation sets it only when its Docker commands
    are done. A Go program cannot run reliably under 1 GiB: the Docker client
    died with "fatal error: out of memory" and exit status 2 in about one run
    in twelve, which stopped a Compose move at the destination (OL-081). The
    cap used to be set at the start of preparation."""
    resource.setrlimit(resource.RLIMIT_AS, (ARCHIVE_ADDRESS_SPACE, ARCHIVE_ADDRESS_SPACE))


def unpack(archive, output, limit):
    flags = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
    if isinstance(archive, int):
        # Reopen the agent's verified inode read-only. A duplicate of the
        # original descriptor would retain its receive-time write permission.
        fd = os.open(f"/proc/self/fd/{archive}", os.O_RDONLY | os.O_NONBLOCK)
    else:
        fd = os.open(archive, flags)
    with os.fdopen(fd, "rb") as source:
        original = os.fstat(source.fileno())
        require(stat.S_ISREG(original.st_mode) and original.st_uid == os.geteuid() and
                not original.st_mode & 0o022, "archive must be an administrator-owned regular file")
        with decoded_archive(source) as decoded:
            checked = subprocess.run([sys.executable, "-I", "-B", str(Path(__file__).resolve()),
                                      "validate-archive", str(limit)], stdin=decoded,
                                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                     timeout=10800, **archive_worker_options())
            if checked.returncode == 42:
                raise Refusal("expanded archive exceeds the destination limit; increase migration storage limits and reconcile the move")
            require(checked.returncode == 0, "archive validation failed")
        # Both passes use the same open inode in the locked private staging
        # directory. The parser and decompressor never receive a staging path.
        require(os.fstat(source.fileno()).st_ctime_ns == original.st_ctime_ns, "staged archive changed")
        with decoded_archive(source) as decoded:
            restored = subprocess.run(["tar", *METADATA, "-xpf", "-", "-C", str(output)],
                                      stdin=decoded, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                      env={"PATH": os.defpath, "LC_ALL": "C"}, timeout=10800)
            require(restored.returncode == 0, "archive restoration failed")
        require(os.fstat(source.fileno()).st_ctime_ns == original.st_ctime_ns, "staged archive changed")
    run(["sync", "-f", str(output)])


METADATA = ["--numeric-owner", "--acls", "--xattrs", "--xattrs-include=*", "--sparse"]


def check_lxc_network(fields, interfaces=Path("/sys/class/net")):
    kind = fields.get("lxc.net.0.type")
    link = fields.get("lxc.net.0.link", "")
    require(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}", link), "invalid LXC parent interface")
    device = interfaces / link
    if kind == "veth":
        require((device / "bridge").is_dir(), "configured Linux bridge is unavailable on this node")
    elif kind == "macvlan":
        mode = fields.get("lxc.net.0.macvlan.mode")
        require(mode in (None, "bridge", "private", "vepa"), "unsupported macvlan mode")
        require((device / "type").is_file() and (device / "flags").is_file() and
                (device / "type").read_text().strip() == "1", "macvlan requires an Ethernet parent on this node")
        flags = int((device / "flags").read_text().strip(), 16)
        require(flags & 1 and not flags & 8, "macvlan parent is down or is a loopback interface")
    else:
        raise Refusal("supported LXC network types are veth and macvlan")


# Why a start on this server failed (OL-064, D-049). The rule that no native
# output crosses the helper boundary stays: LXC writes its own log, at ERROR
# level, into a root-only folder of the plugin; this helper reads it, keeps
# only one of the fixed classes below, and says where the log is. Compose
# failures are classed from exit status and four fields of `docker inspect`
# (status, exit code, out-of-memory flag, health status), never from text.
START_LOG_FOLDER = "startlogs"

GATE_PROGRAM = "/usr/bin/nodecontrold"
BOOT = Path("/boot")
BOOT_STATE_REFUSAL = ("the plugin's state folder is on the boot device (/boot), where MOS removes the execute permission "
                      "at every boot, so an LXC start check kept there would stop the container from starting again. "
                      "Finish setup on a pool (Setup on the plugin page) before adopting or moving LXC containers")
GATE_REFUSAL = ("MOS NodeControl: start refused: the start check program is missing, so this server cannot tell "
                "whether it may run this container. See Uninstalling in the MOS NodeControl documentation.")


def gate_name_refusal(name):
    """The printf format the start check prints for a container with another name (%s: the name LXC gave)."""
    return (f'MOS NodeControl: start refused: container "%s" carries the MOS NodeControl start check of container "{name}", '
            f'so it is a copy, a backup restored under another name, or a renamed container. If {name} runs on another server, '
            'starting this copy would run it twice. See "A copy of a managed container does not start" in the MOS NodeControl '
            'troubleshooting guide.')


def gate_script(state, workload, name):
    """The LXC start check; agent/internal/migration/gate.go GateScript writes the same bytes.

    The name check is in the script and the decision program gets the workload ID alone, the call
    every version understands, so going back to an older version keeps owned containers starting."""
    kept = str(Path(state) / "authority" / "nodecontrold")
    check = ""
    if name:
        check = (f"if [ \"$LXC_NAME\" != '{name}' ]; then\n"
                 f"\tprintf '{gate_name_refusal(name)}\\n' \"$LXC_NAME\" >&2\n"
                 "\texit 1\n"
                 "fi\n")
    return ("#!/bin/sh\n"
            "# MOS NodeControl start check: this container may start only while this server holds its authority.\n"
            f"{check}"
            f"for p in {GATE_PROGRAM} '{kept}'; do\n"
            f"\tif [ -x \"$p\" ]; then exec \"$p\" may-start {workload}; fi\n"
            "done\n"
            f"echo '{GATE_REFUSAL}' >&2\n"
            "exit 1\n").encode()


def legacy_gate_script(workload):
    """The start check of 0.9.20 and earlier."""
    return f"#!/bin/sh\nexec {GATE_PROGRAM} may-start {workload}\n".encode()


def two_argument_gate_script(state, workload, name):
    """The start check unreleased development builds after 0.9.20 wrote (name as a second argument)."""
    kept = str(Path(state) / "authority" / "nodecontrold")
    return ("#!/bin/sh\n"
            "# MOS NodeControl start check: this container may start only while this server holds its authority.\n"
            f"for p in {GATE_PROGRAM} '{kept}'; do\n"
            f"\tif [ -x \"$p\" ]; then exec \"$p\" may-start {workload} {name}; fi\n"
            "done\n"
            f"echo '{GATE_REFUSAL}' >&2\n"
            "exit 1\n").encode()

START_LOG_LIMIT = 64 * 1024
START_WORDS = {
    "gate": "the plugin's start gate refused it",
    "config": "LXC could not read its settings",
    "network": "its network device could not be set up",
    "rootfs": "its root filesystem or a mount could not be set up",
    "exited": "a container stopped right after it started",
    "unhealthy": "a container's health check failed",
    "oom": "a container ran out of memory",
    "missing": "Docker created no container for it",
    "port": "a port it publishes is already in use on this server",
    "unknown": "the reason is not one the plugin recognises",
}
# One LXC log line: `<prefix> [<name>] <time> <LEVEL> <module> - <file>:<function>:<line> - <message>`
# (lxc 7.0.0 src/lxc/log.c L351 to L361, log_append_logfile; at most 4096 bytes). The name is the container's; it is
# never matched, so a container named "network" cannot choose its class.
LXC_LOG_LINE = re.compile(r"\S+(?: \S+)? \S+ (?:ERROR|CRIT|ALERT|FATAL)\s+([a-z_0-9]+) - [^ :]+:([a-z_0-9]+):\d+ - (.*)")
LXC_CLASSES = (
    # lxc src/lxc/start.c L1037 (lxc_init).
    ("gate", lambda module, func, msg: msg.startswith("Failed to run lxc.hook.pre-start ")),
    # lxc src/lxc/parse.c L135, L171; confile.c L5430.
    ("config", lambda module, func, msg: module in ("parse", "confile")
     or msg.startswith(("Failed to parse config", "Unknown network configuration key"))),
    # lxc src/lxc/network.c (every message), start.c L2032.
    ("network", lambda module, func, msg: module == "network"
     or msg.startswith(("Failed to create the network", "Failed to setup netdev", "Failed to create network device"))),
    # lxc src/lxc/conf.c L300, L1180, L3401, L3776, L3820; start.c L2072; storage modules.
    ("rootfs", lambda module, func, msg: module in ("dir", "storage", "loop", "overlay", "btrfs", "zfs", "lvm", "rbd", "nbd", "rsync", "storage_utils")
     or msg.startswith(("Failed to setup rootfs", "Failed to mount rootfs", "Failed to setup mount entries", "Failed to pivot_root"))),
)


def lxc_start_class(log):
    """The fixed class for an LXC log (bytes, at most START_LOG_LIMIT). Never raises."""
    found = set()
    try:
        for line in log[:START_LOG_LIMIT].decode("utf-8", "replace").split("\n"):
            m = LXC_LOG_LINE.fullmatch(line.rstrip("\r"))
            if not m:
                continue
            for key, test in LXC_CLASSES:
                if test(m[1], m[2], m[3]):
                    found.add(key)
    except Exception:  # noqa: BLE001 - classification must never hide the start failure
        return "unknown"
    # The earliest cause in the start sequence wins: a refused gate stops LXC
    # before the network or the rootfs is touched.
    return next((key for key, _ in LXC_CLASSES if key in found), "unknown")


def published_ports(model):
    """The ports a Compose model publishes, one "<protocol>/<address>/<port>" each
    (the address empty for all addresses), for the agent's check that the
    destination has them free (D-091). An entry of another form is left out:
    the agent then does not judge that port."""
    out = set()
    services = model.get("services") if isinstance(model, dict) else None
    for service in (services.values() if isinstance(services, dict) else ()):
        ports = service.get("ports") if isinstance(service, dict) else None
        for port in (ports if isinstance(ports, list) else ()):
            if not isinstance(port, dict):
                continue
            proto, host, number = port.get("protocol", "tcp"), port.get("host_ip", ""), str(port.get("published", ""))
            if proto in ("tcp", "udp") and isinstance(host, str) and re.fullmatch(r"[0-9A-Fa-f:.]{0,45}", host) \
                    and re.fullmatch(r"[0-9]{1,5}", number):
                out.add(f"{proto}/{host}/{number}")
    return sorted(out)[:256]


# How Docker's own error for a container that could not get its published
# port ends: the first when another container holds the port (seen on a MOS
# server, 2026-12-16), the second is the kernel's text when another program
# holds it. Only the end is compared, and only for a container Docker created
# and never started, so a name or command inside the text cannot choose the
# class. The text itself is never kept or reported.
PORT_TAKEN_ENDINGS = ("port is already allocated", "address already in use")


def compose_start_class(states):
    """The fixed class from Docker's state of each project container (parsed
    `docker inspect --format {{json .State}}`). Enumerated fields are read, and
    the end of the error text is compared with PORT_TAKEN_ENDINGS."""
    try:
        if not states:
            return "missing"
        if any(s.get("OOMKilled") is True for s in states):
            return "oom"
        if any((s.get("Health") or {}).get("Status") == "unhealthy" for s in states):
            return "unhealthy"
        if any(s.get("Status") == "created" and isinstance(s.get("Error"), str)
               and s["Error"].rstrip().endswith(PORT_TAKEN_ENDINGS) for s in states):
            return "port"
        if any(s.get("Status") in ("exited", "dead") for s in states):
            return "exited"
    except Exception:  # noqa: BLE001
        pass
    return "unknown"


# Containers that share a network (OL-066, D-050). A container that uses
# another container's network (`--network container:<x>`, Compose's
# `network_mode: container:<x>` or `service:<x>`) cannot run without it. If
# only one of such a pair moved, the one left behind would lose its network,
# and MOS's Docker watchdog acts on such pairs (docs/mos-platform-notes.md).
# The move check refuses both directions and names both containers.
CONTAINER_NAME = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}")


def shown_name(name):
    """A container name for a refusal: Docker's name syntax, else a fixed word."""
    name = name[1:] if isinstance(name, str) and name.startswith("/") else name
    return name if isinstance(name, str) and CONTAINER_NAME.fullmatch(name) else "another container"


def shared_network_target(mode):
    """The container named by `container:<x>` (or Compose's `service:<x>`), else None."""
    if isinstance(mode, str) and mode.startswith(("container:", "service:")):
        return mode.partition(":")[2]
    return None


def check_shared_networks(members, containers):
    """`members` maps the project's container IDs to names; `containers` is
    `docker inspect` of every container on this server. Refuse when one side
    of a shared network is in the project and the other is not."""
    names = {shown_name(n): cid for cid, n in members.items() if shown_name(n) != "another container"}

    def member(ref):
        """The project container `ref` names (by name, full ID or an ID prefix of
        at least 12 hex characters), or None."""
        if ref in members:
            return ref
        if ref in names:
            return names[ref]
        if len(ref) >= 12 and re.fullmatch(r"[a-f0-9]+", ref):
            return next((cid for cid in members if cid.startswith(ref)), None)
        return None

    for obj in containers:
        cid = obj.get("Id", "")
        target = shared_network_target((obj.get("HostConfig") or {}).get("NetworkMode"))
        if target is None:
            continue
        parent_id = member(target)
        inside, parent_inside = cid in members, parent_id is not None
        if inside == parent_inside:
            continue
        child = shown_name(obj.get("Name"))
        parent = shown_name(members[parent_id]) if parent_inside else shown_name(target)
        if inside:
            raise Refusal(f"container {child} in this project uses the network of {parent}, which is not part of the move; "
                          "a container that shares another container's network cannot be moved without it")
        raise Refusal(f"container {child} on this server uses the network of {parent} in this project; "
                      "moving the project would leave it without a network")


class Runtime:
    def __init__(self, request):
        self.p = p = request["profile"]
        self.g = request["grant"]
        # Names (self.pool, self.data, self.definition, self.template, self.state,
        # self.permit, self.gate_name) are what native tools and configuration see.
        # Every file operation below goes through a held folder (the *_io paths).
        self.pool = canonical(request["pool"])
        self.archive_fd = request.get("archivefd")
        self.state = canonical(request["state"])
        self.data, self.definition, self.template = (canonical(p[k]) for k in ("data", "definition", "template"))
        self.name = p["name"]
        self.guest = p["guest"]
        self.lxc = p["kind"] == "lxc"
        self.key = request["stagekey"]
        for path in (self.data, self.definition):
            require(path.is_relative_to(self.pool) and path != self.pool and
                    not path.is_relative_to(self.pool / PRIVATE), "workload must be on the selected pool")
        require(not self.state.is_relative_to(self.pool) or self.state.is_relative_to(self.pool / PRIVATE),
                "the state folder on a pool must be inside the plugin's folder")
        require(not self.definition.is_relative_to(self.data) and not self.template.is_relative_to(self.data)
                and self.template != self.definition and not self.state.is_relative_to(self.data)
                and self.template.is_relative_to(self.state), "overlapping runtime paths")
        if self.lxc:
            require(self.definition.name == "config" and self.definition.parent.name == self.name
                    and self.data == self.definition.parent / "rootfs", "profile must map the runtime's directory-backed LXC")
        else:
            require(self.definition.parent.name == "compose_" + self.name, "MOS Compose working directory required")
            require(self.definition.name in ("compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"),
                    "expected the MOS Compose project definition")
        # The LXC folder, or the Compose AppData folder, is the base the workload folder sits in.
        self.preview = "poolfd" in request
        self.tree = Tree(self.pool, [self.definition.parent.parent], readonly=self.preview)
        self.state_tree = self.tree.state_tree(self.state, request.get("state_pool"))
        mount = self.tree.open(self.pool)
        transfers = self.pool / PRIVATE / "transfers"
        if self.preview:
            require("stagefd" not in request and "stage" not in request and self.archive_fd is None,
                    "a placement preview cannot use a transfer descriptor")
            st = os.fstat(request["poolfd"])
            require((st.st_dev, st.st_ino) == mount.identity(), CHANGED)
            try:
                held = self.tree.open(transfers)
            except FileNotFoundError:
                # Before the first LXC move only the pool is needed to
                # compare the device. Compose always needs its permit path.
                require(self.lxc, "the prepared Compose transfer folder is missing")
                held = mount
            self.stage = held.io
        else:
            held = self.tree.open(transfers)
            if "stagefd" in request:
                # The agent pinned the transfer folder. Match the checked folder here.
                fd = request["stagefd"]
                st = os.fstat(fd)
                require((st.st_dev, st.st_ino) == held.identity(), CHANGED)
                self.stage = Path(f"/proc/{os.getpid()}/fd/{fd}")
            else:
                require(canonical(request["stage"]) == transfers, "the transfer folder must be the plugin's folder on the pool")
                self.stage = held.io
        self.stage_folder = held
        state = self.state_folder = self.state_tree.open(self.state)
        self.workdir = self.tree.open(self.definition.parent)
        self.data_parent = self.tree.open(self.data.parent)
        self.template_io = self.state_tree.entry(self.template)
        self.definition_io = self.workdir.io / self.definition.name
        self.data_io = self.data_parent.io / self.data.name
        try:
            st = os.lstat(self.data_io)
            self.data_identity = (st.st_dev, st.st_ino) if stat.S_ISDIR(st.st_mode) else None
        except FileNotFoundError:
            self.data_identity = None
        for folder in (self.workdir, self.data_parent):
            require(os.fstat(folder.fd).st_dev == os.fstat(held.fd).st_dev, "workload must be on the selected pool")
        self.gate_name = self.state / "authority" / (p["id"] + ".hook")
        require(re.fullmatch(r"[/a-zA-Z0-9_.-]+", str(self.gate_name)), "unsupported hook pathname")
        if self.preview:
            # An LXC target may have no start check until its first move.
            if os.path.lexists(state.io / "authority"):
                self.state_tree.open(self.gate_name.parent)
        else:
            self.gate = self.state_tree.open(self.gate_name.parent, create=self.state.is_relative_to(self.state_tree.pool)).io / self.gate_name.name
        self.template_bytes = private_file(self.template_io)
        if self.lxc:
            # MOS takes the execute permission off everything under /boot at every boot
            # (mos-rootfs init), so a start check kept there would stop the container for good.
            require(not self.state.is_relative_to(BOOT), BOOT_STATE_REFUSAL)
            require(not os.statvfs(state.io).f_flag & os.ST_NOEXEC, "state filesystem must permit the LXC pre-start hook")
            # Bind the checked LXC folder to the one the LXC tools use (a bind mount on MOS).
            self.native_base = self.lxc_base()
            require(self.tree.open(self.definition.parent.parent).resolves(self.native_base), "profile must map the runtime's directory-backed LXC")
        else:
            self.permit = transfers / (p["id"] + ".permit")
            self.permit_io = self.stage / self.permit.name
            self.project = self.definition.parent.name
            # Compose names MOS's project after this folder, in lower case (compose_plan.project_name).
            require(re.fullmatch(r"compose_[a-z0-9][a-z0-9_-]{0,62}", self.project),
                    "Compose stack names with capital letters or dots are not supported; give the stack a lower-case name in MOS")
            self.compose_bin = ["docker-compose"] if shutil.which("docker-compose") else ["docker", "compose"]

    def lxc_base(self):
        return Path(run(["lxc-config", "lxc.lxcpath"], capture=True)).resolve(strict=True)

    def bound(self):
        """Every name a native tool will be given still reaches the held object."""
        ok = (self.workdir.resolves(self.definition.parent) and self.stage_folder.resolves(self.stage_folder.name)
              and self.state_folder.resolves(self.state)
              and self.data_parent.resolves(self.data.parent) and same_entry(self.data, self.data_io)
              and same_entry(self.definition, self.definition_io))
        if self.lxc:
            ok = ok and self.workdir.resolves(self.native_base / self.name)
        require(ok, CHANGED)

    def native(self, args, **kw):
        # Native tools take the workload by name. Check before and after; a change
        # between the two fails closed and the agent's existing error path applies.
        self.bound()
        try:
            return run(args, **kw)
        finally:
            self.bound()

    def volume_dir(self, mountpoint):
        """Hold `<Docker folder>/volumes/<name>` and return the descriptor path of its `_data`."""
        path = canonical(mountpoint)
        require(path.name == "_data" and path.parent.parent.name == "volumes", "Docker volume must use the selected local pool")
        root = path.parents[2]
        if root not in self.tree.bases:
            self.tree.base(root)
        return self.tree.open(path.parent).io / "_data"

    def file(self, suffix):
        return self.stage / (self.key + "." + suffix)

    def lxc_config(self, data):
        text = data.decode()
        pairs = []
        for line in text.splitlines():
            if not line.strip() or line.lstrip().startswith("#"):
                continue
            k, sep, v = line.partition("=")
            require(sep and not v.rstrip().endswith("\\"), "unsupported LXC config syntax")
            pairs.append((k.strip(), v.strip()))
        for k, v in pairs:
            if self.g.get("keep_stopped") and k == "lxc.start.auto":
                require(v == "0", "disable autostart before moving a stopped LXC container")
            if k == "lxc.include":
                require(v in ("/usr/share/lxc/config/common.conf", "/usr/share/lxc/config/common.conf.d/"),
                        "nonstandard host configuration include")
            if k.startswith("lxc.hook."):
                require(k == "lxc.hook.pre-start" and v == str(self.gate_name), "custom LXC hook refused")
            require(k not in ("lxc.mount.entry", "lxc.mount.fstab", "lxc.idmap", "lxc.execute.cmd") and
                    not k.startswith(("lxc.cgroup.devices", "lxc.cgroup2.devices", "lxc.net.1.")), "unsupported LXC host dependency")
        values = dict(pairs)
        if "lxc.net.0.type" in values:
            check_lxc_network(values)
        rootfs = Path(values.get("lxc.rootfs.path", "").removeprefix("dir:"))
        require(rootfs.is_absolute() and rootfs.name == "rootfs" and self.data_parent.resolves(rootfs.parent)
                and not rootfs.is_symlink(), "LXC rootfs mapping differs")
        require(values.get("lxc.net.0.hwaddr", "").lower() == self.guest["mac"].lower() and
                values.get("lxc.net.0.link") == self.guest["network"], "LXC network or pinned MAC differs")
        require(values.get("lxc.uts.name", self.name) == self.name, "LXC name differs")
        return text

    def install_gate(self, data):
        text = self.lxc_config(data)
        require(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}", self.name), "unsupported container name")
        hook = gate_script(self.state, self.p["id"], self.name)
        if self.gate.exists():
            existing = private_file(self.gate)
            if existing != hook:
                # A start check of an earlier version is rewritten in the current form.
                require(existing in (legacy_gate_script(self.p["id"]), gate_script(self.state, self.p["id"], ""),
                                     two_argument_gate_script(self.state, self.p["id"], self.name)),
                        "existing hook differs")
                write(self.gate, hook, 0o700, replace=True)
        else:
            write(self.gate, hook, 0o700)
        if not re.search(r"^\s*lxc\.hook\.pre-start\s*=\s*" + re.escape(str(self.gate_name)) + r"\s*$", text, re.M):
            text += "\nlxc.hook.pre-start = " + str(self.gate_name) + "\n"
        return text.encode()

    def compose(self, *args, definition=None, capture=False):
        override = self.definition.parent / "mos.override.yaml"
        extras = ["-f", str(override)] if (self.workdir.io / override.name).is_file() else []
        return self.native([*self.compose_bin, "--project-directory", str(self.definition.parent), "-p", self.project,
                    "-f", str(definition or self.definition), *extras, *args], capture=capture)

    def compose_check(self, definition, source):
        model = json.loads(self.compose("config", "--format", "json", definition=definition, capture=True))
        require(model.get("services") and not model.get("secrets") and not model.get("configs"), "unsupported Compose dependencies")
        volumes = model.get("volumes", {})
        managed = set()
        ordinary = {}
        self.published = published_ports(model)
        for service in model["services"].values():
            gated = False
            require(service.get("image") and not any(service.get(k) for k in
                    ("build", "devices", "volumes_from", "privileged", "develop", "profiles", "deploy")),
                    "Compose requires locally available images and ordinary services")
            run(["docker", "image", "inspect", service["image"]])
            for v in service.get("volumes", []):
                if v["type"] == "bind":
                    path = Path(v["source"])
                    if path == self.permit:
                        require(v.get("read_only") and v.get("target") == "/run/nodecontrol.permit"
                                and not v.get("bind", {}).get("create_host_path", False),
                                "permission mount must be read-only with create_host_path false")
                        gated = True
                        continue
                    require(not v.get("bind", {}).get("create_host_path", False), "bind mounts must disable automatic host directory creation")
                else:
                    require(v["type"] == "volume" and v.get("source") in volumes, "anonymous or unsupported volume")
                    spec = volumes[v["source"]]
                    opts = spec.get("driver_opts", {})
                    require(not spec.get("external") and spec.get("driver", "local") == "local", "external or nonlocal volume")
                    if not opts:
                        key = v["source"]
                        require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", key), "invalid volume key")
                        ordinary[key] = spec["name"]
                        if source:
                            actual = self.volume(spec["name"])
                            require((actual.get("Labels") or {}).get("com.docker.compose.project") == self.project or
                                    (actual.get("Labels") or {}).get("org.mos-nodecontrol.workload") == self.p["id"],
                                    "volume is owned by another project")
                            managed.add(actual["Mountpoint"])
                        else:
                            if spec["name"] in run(["docker", "volume", "ls", "-q"], capture=True).splitlines():
                                v = self.volume(spec["name"])
                                require((v.get("Labels") or {}).get("com.docker.compose.project") == self.project and
                                        not any(self.volume_dir(v["Mountpoint"]).iterdir()), "destination named volume has data or a different owner")
                        continue
                    require(opts.get("type") == "none" and opts.get("o") == "bind", "unsupported local volume driver options")
                    path = Path(opts["device"])
                    if source:
                        actual = json.loads(run(["docker", "volume", "inspect", spec["name"]], capture=True))[0]
                        require(actual["Options"] == opts, "existing named-volume mapping differs")
                require(path.is_relative_to(self.data) and path.resolve() == path and (not source or path.exists()), "unmapped data mount")
                managed.add(str(path))
            require(gated, "every Compose service needs the persistent permission mount")
        require(managed or ordinary, "explicit persistent mappings required")
        if source:
            members = set(self.project_containers())
            inspected = []
            for cid in run(["docker", "ps", "-aq", "--no-trunc"], capture=True).splitlines():
                obj = json.loads(run(["docker", "inspect", cid], capture=True))[0]
                inspected.append(obj)
                for m in obj.get("Mounts", []):
                    path = Path(m["Source"]).resolve()
                    if m["Type"] == "volume":
                        v = json.loads(run(["docker", "volume", "inspect", m["Name"]], capture=True))[0]
                        if (v.get("Options") or {}).get("device"):
                            path = Path(v["Options"]["device"]).resolve()
                        elif cid in members or path.stat().st_dev == self.stage.stat().st_dev:
                            path = self.pool_path(path)
                    if cid in members:
                        require(str(path) in managed or path == self.permit, "runtime has an unenumerated volume")
                    else:
                        require(not (str(path) in managed or path.is_relative_to(self.data) or self.data.is_relative_to(path)), "another container shares workload data")
            # A container on either side of a shared network (OL-066, D-050).
            check_shared_networks({o.get("Id", ""): o.get("Name", "") for o in inspected if o.get("Id") in members}, inspected)

        return ordinary

    def pool_path(self, original):
        path = original.resolve(strict=True)
        if path.is_relative_to(self.pool):
            return path
        # Docker can report a bind-mounted alias such as its default data root.
        # Resolve the filesystem root and confirm the inode before cross-directory renames.
        entries = []
        for line in Path("/proc/self/mountinfo").read_text().splitlines():
            fields = line.split()
            entries.append((Path(unescape(fields[4])), Path(unescape(fields[3])), fields[2]))
        bind, root, dev = max((e for e in entries if path.is_relative_to(e[0])), key=lambda e: len(e[0].parts))
        for mount, pool_root, device in entries:
            actual = root / path.relative_to(bind)
            if mount == self.pool and device == dev and actual.is_relative_to(pool_root):
                candidate = self.pool / actual.relative_to(pool_root)
                if candidate.is_dir() and candidate.samefile(original):
                    return candidate
        raise Refusal("Docker volume is outside the selected pool")

    def volume(self, name):
        v = json.loads(run(["docker", "volume", "inspect", name], capture=True))[0]
        path = self.pool_path(Path(v["Mountpoint"]))
        v["Mountpoint"] = str(path)
        require(v["Driver"] == "local" and not v.get("Options") and path.resolve() == path
                and path.is_relative_to(self.pool) and not path.is_relative_to(self.data) and not self.data.is_relative_to(path),
                "Docker volume must use the selected local pool")
        held = self.volume_dir(path)
        require(held.is_dir() and not held.is_symlink() and held.stat().st_dev == self.stage.stat().st_dev,
                "Docker volume must use the selected local pool")
        return v

    def layout(self):
        config = json.loads(self.compose("config", "--format", "json", definition=self.template, capture=True))
        layout = {}
        for name, service in config["services"].items():
            image = run(["docker", "image", "inspect", "--format", "{{.Id}}", service["image"]], capture=True)
            require(image.startswith("sha256:"), "cannot verify local image identity")
            mounts = []
            for mount in service.get("volumes", []):
                source = mount["source"]
                if mount["type"] == "bind":
                    if Path(source) == self.permit:
                        continue
                    source = str(Path(source).relative_to(self.data))
                elif mount["type"] == "volume":
                    opts = config["volumes"][source].get("driver_opts", {})
                    if opts:
                        source += ":" + str(Path(opts["device"]).relative_to(self.data))
                mounts.append((mount["type"], source, mount["target"], bool(mount.get("read_only"))))
            layout[name] = [image, sorted(mounts)]
        return hashlib.sha256(json.dumps(layout, sort_keys=True).encode()).hexdigest()

    def project_containers(self):
        return run(["docker", "ps", "-aq", "--no-trunc", "--filter",
                    "label=com.docker.compose.project=" + self.project], capture=True).splitlines()

    def snapshots(self):
        """The container's MOS snapshot folder (`snaps` beside config and rootfs), or
        None. It must be a real folder: a link or a file there is refused (OL-070)."""
        if not self.lxc:
            return None
        snaps = self.workdir.io / "snaps"
        try:
            st = os.lstat(snaps)
        except FileNotFoundError:
            return None
        require(stat.S_ISDIR(st.st_mode), "the container's snaps entry is a link or not a folder; "
                "remove it or make it MOS's snapshot folder, then try again")
        return snaps

    def retain_snapshots(self):
        """Move MOS's snapshots of a fenced container into the retained data (OL-070,
        D-086). A snapshot taken before preparation has a config without the start check
        and a full copy of the data; left in LXC's folder it could start a second copy.
        Kept with the retained data, nothing there can start it, and removing the
        retained data deletes it. Safe to repeat after a crash."""
        kept = self.file("snaps")
        snaps = self.snapshots()
        if snaps is not None:
            require(not os.path.lexists(kept), "a new snaps folder appeared in the container's folder after its "
                    "snapshots were kept with the retained data; inspect it before resuming")
            self.tree.rename(snaps, kept, identity_of(snaps))
        require(not os.path.lexists(self.workdir.io / "snaps"), "the container's snapshots reappeared during quarantine")

    def source_check(self):
        self.snapshots()
        require(self.data_identity is not None and self.data_identity == identity_of(self.data_io)
                and self.data_identity[0] == self.stage.stat().st_dev, "workload data missing or on another device")
        require(run(["findmnt", "-n", "-o", "FSTYPE", "--mountpoint", str(self.pool)], capture=True) == "ext4",
                "source requires a mounted ext4 pool")
        roots = [self.data]
        held = [self.data_io]
        data = private_file(self.definition_io)
        if self.lxc:
            def settings(raw):
                parsed = {}
                for line in self.lxc_config(raw).splitlines():
                    if not line.strip() or line.lstrip().startswith("#"):
                        continue
                    key, _, value = line.partition("=")
                    key = key.strip()
                    if key not in ("lxc.rootfs.path", "lxc.uts.name", "lxc.hook.pre-start"):
                        parsed.setdefault(key, []).append(value.strip())
                return parsed
            require(settings(data) == settings(self.template_bytes), "source configuration changed since preparation")
        else:
            require(data == self.template_bytes, "MOS working and approved Compose definitions differ")
            volumes = self.compose_check(self.definition, True)
            for name in sorted(set(volumes.values())):
                path = Path(self.volume(name)["Mountpoint"])
                roots.append(path)
                held.append(self.volume_dir(path))
        for line in Path("/proc/self/mountinfo").read_text().splitlines():
            mount = Path(re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), line.split()[4]))
            require(not any(mount.is_relative_to(root) for root in roots), "nested or independently mounted data refused")
        # The native walkers get descriptor paths, so a renamed folder cannot redirect them.
        special = run(["find", *map(str, held), "-xdev", "!", "(", "-type", "f", "-o", "-type", "d", "-o",
                       "-type", "l", ")", "-printf", "x", "-quit"], capture=True, timeout=10800)
        require(not special, "the source contains a special file unsupported by the migration archive")
        # Include sparse logical sizes and count shared hard links once, as the
        # staging archive does. The workload may still be writing at this point.
        usage = run(["du", "--bytes", "--summarize", "--total", "--one-file-system", "--",
                     *map(str, held)], capture=True, timeout=10800)
        apparent = int(usage.splitlines()[-1].split("\t", 1)[0])
        limit = self.guest["expanded_bytes"]
        require(apparent <= limit, f"source needs at least {(apparent + 1048575) // 1048576} MiB expanded; increase storage limits on both nodes")
        require(self.guest.get("archive_bytes", 0) > 0 and self.guest.get("expanded_bytes", 0) > 0
                and shutil.disk_usage(self.pool).free >= self.guest["archive_bytes"], "insufficient source archive budget")

    def adopt(self):
        self.source_check()
        if self.lxc:
            data = private_file(self.definition_io)
            guarded = self.install_gate(data)
            if guarded != data:
                write(self.definition_io, guarded, 0o600, replace=True)

        else:
            if not self.permit_io.exists():
                write(self.permit_io, self.p["id"].encode(), 0o400)
            require(private_file(self.permit_io) == self.p["id"].encode(), "invalid Compose permission file")

    def quarantine(self):
        held = self.file("definition")
        if not held.exists():
            self.source_check()
            if self.lxc:
                original = private_file(self.definition_io)
                require(self.install_gate(original) == original, "LXC start gate is missing")
                state = self.native(["lxc-info", "-n", self.name, "-sH"], capture=True)
                if self.g.get("keep_stopped"):
                    require(state == "STOPPED", "the source container no longer has the reviewed stopped state")
                if state != "STOPPED":
                    self.native(["lxc-stop", "-n", self.name, "-t", "60"])
                require(self.native(["lxc-info", "-n", self.name, "-sH"], capture=True) == "STOPPED", "source still running")
            if not self.lxc:
                mapping = self.compose_check(self.definition, True)
                write(self.file("volumes"), json.dumps(mapping).encode(), replace=True)
                if self.permit_io.exists():
                    move_new(self.permit_io, self.file("spent-permit"))
                require(not os.path.lexists(self.permit_io), "Compose permission still present")
                write(held, self.template_bytes)
            else:
                move_new(self.definition_io, held)
        if self.lxc:
            require(not self.definition_io.exists(), "runtime definition reappeared during quarantine")
        else:
            require(not os.path.lexists(self.permit_io), "Compose permission reappeared")
            self.compose("down", "--remove-orphans", definition=held)
            require(not self.project_containers(), "Compose containers remain on source")
        if not self.file("data").exists():
            self.tree.rename(self.data_io, self.file("data"), self.data_identity)
        require(not os.path.lexists(self.data_io), "runtime data reappeared during quarantine")
        if self.lxc:
            self.retain_snapshots()

    def export(self):
        target = self.file("archive")
        if target.exists():
            return
        source = self.file("data")
        if not self.lxc:
            bundle = self.file("bundle")
            bundle.mkdir(mode=0o700, exist_ok=True)
            if not (bundle / "bind").exists():
                move_new(source, bundle / "bind")
            volumes = bundle / "volumes"
            volumes.mkdir(mode=0o700, exist_ok=True)
            for key, name in json.loads(self.file("volumes").read_text()).items():
                if (volumes / key).exists():
                    continue
                path = self.volume_dir(self.volume(name)["Mountpoint"])
                require(not run(["docker", "ps", "-aq", "--filter", "volume=" + name], capture=True),
                        "retained volume is still attached")
                slot = self.file("volume-" + key)
                receipt = self.file("original-" + key)
                if not receipt.exists():
                    write(receipt, str(path.stat().st_ino).encode())
                original = int(receipt.read_text())
                if not slot.exists():
                    slot.mkdir(mode=0o700)
                if path.stat().st_ino == original:
                    require(not any(slot.iterdir()), "volume quarantine slot contains data")
                    exchange(slot, path)
                require(slot.stat().st_ino == original, "source volume identity changed")
                move_new(slot, volumes / key)
            source = bundle
        with tempfile.NamedTemporaryFile(dir=self.stage, delete=False) as f:
            tmp = Path(f.name)
        try:
            try:
                run(["tar", "--zstd", *METADATA, "--one-file-system", "--format=pax", "-cpf", str(tmp), "-C", str(source), "."], timeout=10800, file_limit=self.guest["archive_bytes"])
            except Refusal:
                if tmp.stat().st_size >= self.guest["archive_bytes"]:
                    raise Refusal("source archive reached its limit; increase migration storage limits on both nodes and reconcile the move")
                raise
            require(tmp.stat().st_size <= self.guest["archive_bytes"], "archive exceeds source profile budget")
            with tmp.open("rb") as f:
                os.fsync(f.fileno())
            move_new(tmp, target)
        finally:
            tmp.unlink(missing_ok=True)

    def target_check(self):
        require(self.guest.get("memory_bytes", 0) > 0, "destination profile requires a memory budget")
        require(not os.path.lexists(self.data_io) and (not self.lxc or not os.path.lexists(self.definition_io)), "destination workload path exists")
        if self.lxc:
            self.lxc_config(self.template_bytes)
        else:
            require(not os.path.lexists(self.permit_io) and private_file(self.definition_io) == self.template_bytes,
                    "destination requires a registered, gated MOS stack")
            require(not run(["docker", "ps", "-q", "--filter", "label=com.docker.compose.project=" + self.project], capture=True),
                    "destination project is running")
            self.compose_check(self.template, False)
        macs = []
        if self.lxc:
            for address in Path("/sys/class/net").glob("*/address"):
                value = address.read_text().strip()
                if re.fullmatch(r"[0-9a-f:]{17}", value) and value != "00:00:00:00:00:00" and not int(value[:2], 16) & 1:
                    macs.append(value)
            macs.extend(lxc_macs(self.tree.open(self.definition.parent.parent)))
        cpu = Path("/proc/cpuinfo").read_text()
        features = re.search(r"^(?:flags|Features)\s*:\s*(.+)$", cpu, re.M)
        mem = re.search(r"^MemAvailable:\s+(\d+)", Path("/proc/meminfo").read_text(), re.M)
        require(features and mem, "hardware inventory unavailable")
        fs = run(["findmnt", "-n", "-o", "FSTYPE", "--mountpoint", str(self.pool)], capture=True)
        arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(platform.machine())
        return dict(pool=self.pool.name, filesystem=fs, mounted=fs == "ext4", architecture=arch, cpu=features[1].split(),
                    available_memory_bytes=int(mem[1]) * 1024, available_pool_bytes=shutil.disk_usage(self.pool).free,
                    workload_names=[], macs=macs, networks=os.listdir("/sys/class/net"),
                    published=[] if self.lxc else self.published)

    def prepare(self):
        ready = self.file("prepared")
        if ready.exists():
            require(ready.read_text() == self.g["sha256"], "prepared digest mismatch")
            return
        output = self.file("inert")
        if output.exists():
            # A previous extraction may have finished before its receipt.
            # Preserve it for inspection and retry in a new directory.
            move_new(output, self.stage / (output.name + ".partial-" + os.urandom(6).hex()))
        output.mkdir(mode=0o700)
        if not self.lxc:
            require(not self.permit_io.exists(), "destination permission already exists")
            ordinary = self.compose_check(self.template, False)
            write(self.file("expected-volumes"), json.dumps(ordinary).encode(), replace=True)
            self.compose("down", "--remove-orphans")
        archive = self.archive_fd if self.archive_fd is not None else self.file("incoming")
        # From here on preparation starts no Docker or Compose command.
        limit_address_space()
        unpack(archive, output, self.guest["expanded_bytes"])
        data = output
        if not self.lxc:
            require({p.name for p in output.iterdir()} == {"bind", "volumes"}, "invalid Compose bundle")
            expected = json.loads(self.file("expected-volumes").read_text())
            data = output / "bind"
            volumes = output / "volumes"
            require(all(p.is_dir() and not p.is_symlink() for p in (data, volumes)) and
                    {p.name for p in volumes.iterdir()} == set(expected), "volume mapping differs at destination")
            table = {}
            for key, name in expected.items():
                path = volumes / key
                require(path.is_dir() and not path.is_symlink(), "invalid volume member")
                table[key] = [name, path.stat().st_ino]
            write(self.file("volume-inodes"), json.dumps(table).encode(), replace=True)
        write(self.file("inode"), str(data.stat().st_ino).encode(), replace=True)
        write(ready, self.g["sha256"].encode())

    def install_stopped(self):
        require(self.lxc and self.g.get("keep_stopped") is True, "stopped LXC grant required")
        self.activate(keep_stopped=True)

    def activate(self, keep_stopped=False):
        require(self.g.get("keep_stopped", False) is keep_stopped, "activation differs from the transfer grant")
        require(not keep_stopped or self.lxc, "only LXC supports installation without starting")
        require(self.file("prepared").read_text() == self.g["sha256"], "destination preparation receipt missing")
        if self.file("activated").exists():
            return
        inert = self.file("inert")
        staged = inert if self.lxc else inert / "bind"
        if staged.exists():
            move_new(staged, self.data_io)
        if not self.lxc:
            for key, (name, inode) in json.loads(self.file("volume-inodes").read_text()).items():
                run(["docker", "volume", "create", "--label", "org.mos-nodecontrol.transaction=" + self.key,
                     "--label", "org.mos-nodecontrol.workload=" + self.p["id"],
                     "--label", "com.docker.compose.project=" + self.project, "--label", "com.docker.compose.volume=" + key, name])
                v = self.volume(name)
                require((v.get("Labels") or {}).get("com.docker.compose.project") == self.project, "volume name collision")
                path = self.volume_dir(v["Mountpoint"])
                if path.stat().st_ino != inode:
                    require(not any(path.iterdir()) and not run(["docker", "ps", "-aq", "--filter", "volume=" + name], capture=True),
                            "volume is populated or in use")
                    origin = inert / "volumes" / key
                    require(origin.stat().st_ino == inode, "volume staging inode differs")
                    exchange(origin, path)
        require(os.lstat(self.data_io).st_ino == int(self.file("inode").read_text()), "conflicting destination data")
        definition = self.install_gate(self.template_bytes) if self.lxc else self.template_bytes
        if self.definition_io.exists():
            require(private_file(self.definition_io) == definition, "conflicting destination definition")
        else:
            write(self.definition_io, definition)
        if keep_stopped:
            require(self.native(["lxc-info", "-n", self.name, "-sH"], capture=True) == "STOPPED",
                    "the destination could not confirm the container stayed stopped")
            self.record_start(None)
        elif self.lxc:
            if self.native(["lxc-info", "-n", self.name, "-sH"], capture=True) != "RUNNING":
                self.start_lxc()
            self.native(["lxc-wait", "-n", self.name, "-s", "RUNNING", "-t", "60"])
        else:
            if not self.permit_io.exists():
                write(self.permit_io, self.p["id"].encode(), 0o400)
            require(private_file(self.permit_io) == self.p["id"].encode(), "invalid destination permission")
            try:
                self.compose("up", "-d", "--pull", "never", "--no-build", "--wait", "--wait-timeout", "90")
            except Refusal as e:
                if str(e) == CHANGED:
                    raise
                key = self.compose_class()
                self.record_start(key)
                raise Refusal(f"the Compose project did not start on this server: {START_WORDS[key]} (reason: {key}); "
                              f"Docker's own record of it: docker compose -p {self.project} ps -a") from None
            self.record_start(None)
        write(self.file("activated"), self.g["sha256"].encode())

    def start_logs(self):
        """The plugin's root-only folder for start logs, held by descriptor."""
        state = self.state_folder
        try:
            os.mkdir(START_LOG_FOLDER, 0o700, dir_fd=state.fd)
        except FileExistsError:
            pass
        return self.state_tree.open(self.state / START_LOG_FOLDER)

    def record_start(self, key):
        """Keep the class of the last failed start (a fixed word) for the agent's
        status, or remove it after a start that worked."""
        logs = self.start_logs()
        name = self.p["id"] + ".start"
        if key is None:
            with contextlib.suppress(FileNotFoundError):
                os.unlink(name, dir_fd=logs.fd)
            return
        write(logs.io / name, key.encode(), replace=True)

    def start_lxc(self):
        logs = self.start_logs()
        log_name = self.state / START_LOG_FOLDER / (self.p["id"] + ".log")
        require(re.fullmatch(r"[/a-zA-Z0-9_.-]+", str(log_name)), "unsupported log pathname")
        # One file per workload, replaced on each attempt: LXC appends to it.
        with contextlib.suppress(FileNotFoundError):
            os.unlink(log_name.name, dir_fd=logs.fd)
        try:
            require(logs.resolves(log_name.parent), CHANGED)
            self.native(["lxc-start", "-n", self.name, "-d", "-o", str(log_name), "-l", "ERROR"])
        except Refusal as e:
            if str(e) == CHANGED:
                raise
            key = lxc_start_class(self.read_start_log(logs, log_name.name))
            self.record_start(key)
            raise Refusal(f"the LXC container did not start on this server: {START_WORDS[key]} (reason: {key}); "
                          f"LXC's log on this server: {log_name}") from None
        self.record_start(None)

    @staticmethod
    def read_start_log(logs, name):
        try:
            fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK, dir_fd=logs.fd)
        except OSError:
            return b""
        try:
            st = os.fstat(fd)
            if not stat.S_ISREG(st.st_mode) or st.st_uid != os.geteuid():
                return b""
            return os.read(fd, START_LOG_LIMIT)
        finally:
            os.close(fd)

    def compose_class(self):
        states = []
        try:
            for cid in self.project_containers():
                states.append(json.loads(run(["docker", "inspect", "--format", "{{json .State}}", cid], capture=True)))
        except (Refusal, ValueError, OSError, subprocess.SubprocessError):
            return "unknown"
        return compose_start_class(states)


def preview_operation(runtime, action):
    """Observe an existing lock if present. A preview never creates it."""
    require(action in ("layout", "source_check", "target_check"), "a placement preview cannot change a workload")
    if runtime.stage_folder.name == runtime.pool:
        return getattr(runtime, action)()
    try:
        fd = os.open(runtime.stage / (runtime.p["id"] + ".runtime-lock"), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return getattr(runtime, action)()
    try:
        st = os.fstat(fd)
        require(stat.S_ISREG(st.st_mode) and st.st_uid == os.geteuid() and not st.st_mode & 0o022,
                "invalid runtime lock")
        try:
            fcntl.flock(fd, fcntl.LOCK_SH | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Refusal("a workload operation is in progress. Check again when it finishes") from None
        return getattr(runtime, action)()
    finally:
        os.close(fd)


def main():
    if sys.argv[1] == "validate-archive":
        validate_archive(sys.stdin.buffer, int(sys.argv[2]))
        return
    actions = {"layout": "layout", "source-check": "source_check", "target-check": "target_check", "quarantine": "quarantine",
               "prepare": "prepare", "export": "export", "activate": "activate", "install-stopped": "install_stopped", "adopt": "adopt"}
    runtime = Runtime(json.load(sys.stdin))
    if runtime.preview:
        print(json.dumps(preview_operation(runtime, actions[sys.argv[1]])))
        return
    lock = runtime.stage / (runtime.p["id"] + ".runtime-lock")
    with lock.open("ab") as handle:
        fcntl.flock(handle, fcntl.LOCK_EX)
        result = getattr(runtime, actions[sys.argv[1]])()
    print(json.dumps(result))


if __name__ == "__main__":
    try:
        main()
    except ArchiveBudget:
        sys.exit(42)
    except Refusal as e:
        sys.exit(str(e))
    except (OSError, ValueError, KeyError, tarfile.TarError, subprocess.SubprocessError) as e:
        sys.exit(f"native runtime failed ({type(e).__name__}); inspect local profile, storage and native tools")
