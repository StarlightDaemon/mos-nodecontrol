"""Offline native adapter integration. Only machine facts and daemon commands are doubled."""
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch
import uuid

spec = importlib.util.spec_from_file_location("nc_runtime", Path(__file__).resolve().parents[1] / "runtime/runtime.py")
rt = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rt)
execute = rt.run


GATE_GOLDEN = """#!/bin/sh
# MOS NodeControl start check: this container may start only while this server holds its authority.
if [ "$LXC_NAME" != 'web' ]; then
\tprintf 'MOS NodeControl: start refused: container "%s" carries the MOS NodeControl start check of container "web", so it is a copy, a backup restored under another name, or a renamed container. If web runs on another server, starting this copy would run it twice. See "A copy of a managed container does not start" in the MOS NodeControl troubleshooting guide.\\n' "$LXC_NAME" >&2
\texit 1
fi
for p in /usr/bin/nodecontrold '/mnt/p/.mos-nodecontrol/authority/nodecontrold'; do
\tif [ -x "$p" ]; then exec "$p" may-start 11111111-2222-4333-8444-555555555555; fi
done
echo 'MOS NodeControl: start refused: the start check program is missing, so this server cannot tell whether it may run this container. See Uninstalling in the MOS NodeControl documentation.' >&2
exit 1
"""


def fixture_root(base):
    """Start the descriptor walk at `base` and treat its direct children as mounted pools."""
    import contextlib
    stack = contextlib.ExitStack()
    stack.enter_context(patch.object(rt, "SYSTEM_ROOT", Path(base)))
    stack.enter_context(patch.object(rt, "mount_matches", lambda fd, pool: pool.parent == Path(base)))
    return stack


class Moves(unittest.TestCase):
    def setUp(self):
        original_umask = os.umask(0o077)
        self.addCleanup(os.umask, original_umask)
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"])
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name)
        self.workload = str(uuid.uuid4())
        self.grant = {"transaction": str(uuid.uuid4()), "workload": self.workload, "sha256": ""}
        self.running = {}
        self.volume_names = {}
        self.models = {}
        self.current = None

    def command(self, args, **kw):
        tool = args[0]
        current = self.current
        if tool == "lxc-config":
            return str(current / "lxc")
        if tool == "findmnt":
            return "ext4"
        if tool == "lxc-info":
            return "RUNNING" if self.running[str(current)] else "STOPPED"
        if tool in ("lxc-stop", "lxc-start", "lxc-wait"):
            if tool == "lxc-wait":
                self.assertTrue(self.running[str(current)])
            else:
                self.running[str(current)] = tool == "lxc-start"
            return
        if tool in ("docker", "docker-compose"):
            if "config" in args:
                return json.dumps(self.models[str(current)])
            if "down" in args or "up" in args:
                self.running[str(current)] = "up" in args
            if "ps" in args:
                return ""
            if args[1:3] == ["volume","create"]:
                name = args[-1]
                self.allocate(current, name)
            if args[1:3] == ["volume","ls"]:
                return "\n".join(self.volume_names[str(current)])
            if args[1:3] == ["volume","inspect"]:
                path = self.volume_names[str(current)][args[-1]]
                return json.dumps([dict(Mountpoint=str(path), Driver="local", Options=None,
                                        Labels={"com.docker.compose.project":"compose_guest"})])
            return ""
        return execute(args, **kw)

    def allocate(self, pool, name):
        path = pool / "docker" / "volumes" / name / "_data"
        path.mkdir(parents=True,exist_ok=True)
        self.volume_names[str(pool)][name] = path
        return path

    def setup_node(self, label, kind, source):
        pool = self.base / label
        self.current = pool
        state = pool / ".mos-nodecontrol" / "identity"
        stage = pool / ".mos-nodecontrol" / "transfers"
        (state / "authority").mkdir(parents=True)
        stage.mkdir(parents=True)
        self.running[str(pool)] = source
        self.volume_names[str(pool)] = {}
        if kind == "lxc":
            definition = pool / "lxc" / "guest" / "config"
            data = definition.parent / "rootfs"
            template = f"lxc.rootfs.path = dir:{data}\nlxc.net.0.link = guestnet\nlxc.net.0.hwaddr = 02:00:00:00:00:01\n"
        else:
            definition = pool / "appdata" / "compose_guest" / "compose.yaml"
            data = pool / "binddata"
            template = "services: {}\n"  # Compose config is supplied by the daemon double.
            permit = stage / (self.workload + ".permit")
            self.models[str(pool)] = {"volumes":{"db":{"name":"compose_guest_db"}},
                "services":{"web":{"image":"fixture", "volumes":[
                    {"type":"volume","source":"db","target":"/db"},
                    {"type":"bind","source":str(data),"target":"/data","bind":{"create_host_path":False}},
                    {"type":"bind","source":str(permit),"read_only":True,"target":"/run/nodecontrol.permit","bind":{"create_host_path":False}}
                ]}}}
            if source:
                volume = self.allocate(pool, "compose_guest_db")
                (volume / "sql").write_bytes(b"volume fixture")
        definition.parent.mkdir(parents=True)
        (state / "template").write_text(template)
        if source or kind == "compose":
            definition.write_text(template)
        if source:
            data.mkdir()
            (data / "value").write_bytes(b"workload fixture")
            os.link(data / "value",data / "alias")
            (data / "link").symlink_to("value")
            with (data / "sparse").open("wb") as f:
                f.seek(8*1024*1024); f.write(b"end")
        req = dict(stagekey=self.grant["transaction"],state=str(state),stage=str(stage),pool=str(pool),grant=self.grant,
                   profile=dict(id=self.workload,name="guest",kind=kind,definition=str(definition),data=str(data),
                                template=str(state / "template"),guest=dict(memory_bytes=100,archive_bytes=32<<20,expanded_bytes=32<<20,
                                network="guestnet",mac="02:00:00:00:00:01")))
        return rt.Runtime(req)

    def drive(self, kind, interrupt=False):
        # Project worktrees on the test host have shared writable ancestors, and the
        # fixture pools are folders, not mounts. The folder walk starts at our private
        # temp directory and accepts the two fixture pools as mounted; every folder on
        # them is opened and checked by the production rules (tests/folders_test.py).
        with fixture_root(self.base), patch.object(rt,"run",self.command):
            a = self.setup_node("source",kind,True)
            b = self.setup_node("destination",kind,False)
            self.current = a.pool
            with self.subTest("preflight rejects unportable data while the workload is running"):
                pipe = a.data / "nonportable"
                os.mkfifo(pipe)
                with self.assertRaisesRegex(rt.Refusal, "special file"):
                    a.source_check()
                self.assertTrue(self.running[str(a.pool)])
                pipe.unlink()
            a.guest["expanded_bytes"] = 1024
            with self.assertRaisesRegex(rt.Refusal, "increase storage limits"):
                a.source_check()
            self.assertTrue(self.running[str(a.pool)])
            self.assertTrue(a.data.is_dir())
            a.guest["expanded_bytes"] = 32 << 20
            a.adopt()
            a.source_check()
            self.current = b.pool
            self.assertEqual(b.target_check()["filesystem"],"ext4")
            self.current = a.pool
            a.quarantine()
            self.assertFalse(self.running[str(a.pool)])
            a.export()
            backup = a.file("archive")
            self.grant["sha256"] = hashlib.sha256(backup.read_bytes()).hexdigest()
            self.current = b.pool
            shutil.copyfile(backup,b.file("incoming"))
            incoming = b.file("incoming")
            with incoming.open("rb+") as verified:
                # An interrupted housekeeping pass can move a directory entry.
                # The importer must consume the descriptor verified by the agent.
                incoming.rename(b.file("verified"))
                incoming.write_bytes(b"unverified replacement")
                b.archive_fd = verified.fileno()
                if interrupt:
                    def fail_restore_flush(args, **kwargs):
                        if args == ["sync", "-f", str(b.file("inert"))]:
                            # The restore wrote the payload, but storage has
                            # not acknowledged it. Preparation must stay pending.
                            restored = b.file("inert") if kind == "lxc" else b.file("inert") / "bind"
                            self.assertEqual((restored / "value").read_bytes(), b"workload fixture")
                            raise rt.Refusal("simulated destination writeback failure")
                        return self.command(args, **kwargs)

                    with patch.object(rt, "run", fail_restore_flush):
                        with self.assertRaisesRegex(rt.Refusal, "destination writeback failure"):
                            b.prepare()
                    self.assertFalse(b.file("prepared").exists())
                    self.assertFalse(b.data.exists())
                    self.assertFalse(self.running[str(b.pool)])
                b.prepare(); b.prepare()
            self.assertFalse(b.data.exists())
            self.assertFalse(self.running[str(b.pool)])
            if interrupt:
                persist = rt.write
                def interrupt_receipt(path, *args, **kwargs):
                    if path == b.file("activated"):
                        raise OSError("simulated interruption before activation receipt")
                    return persist(path, *args, **kwargs)
                with patch.object(rt, "write", interrupt_receipt), self.assertRaises(OSError):
                    b.activate()
                self.assertFalse(self.running[str(a.pool)])
                self.assertTrue(self.running[str(b.pool)])
            b.activate(); b.activate()
            self.assertTrue(self.running[str(b.pool)])
            self.assertFalse(a.data.exists())
            self.assertEqual((b.data / "value").read_bytes(),b"workload fixture")
            self.assertTrue((b.data / "alias").samefile(b.data / "value"))
            self.assertTrue((b.data / "link").is_symlink())
            self.assertLess((b.data / "sparse").stat().st_blocks * 512,1<<20)
            if kind == "compose":
                self.assertFalse(a.permit.exists())
                self.assertTrue(b.permit.exists())
                self.assertEqual((self.volume_names[str(b.pool)]["compose_guest_db"] / "sql").read_bytes(),b"volume fixture")
                self.assertFalse(any(self.volume_names[str(a.pool)]["compose_guest_db"].iterdir()))
            else:
                self.assertIn("lxc.hook.pre-start", b.definition.read_text())
                self.assertFalse(a.definition.exists())
                # The start check names the container and decides after an uninstall (HARDENING H2, H3).
                for node in (a, b):
                    self.assertEqual(node.gate.read_bytes(), rt.gate_script(node.state, self.workload, "guest"))

    def test_lxc(self):
        self.drive("lxc")

    def test_gate_script_matches_the_agent(self):
        # agent/internal/migration/gate_test.go holds the same text.
        self.assertEqual(rt.gate_script(Path("/mnt/p/.mos-nodecontrol"), "11111111-2222-4333-8444-555555555555", "web").decode(), GATE_GOLDEN)
        self.assertEqual(rt.gate_script(Path("/s"), "u", "").count("may-start u;".encode()), 1)
        # The decision program gets the workload ID alone, the call 0.9.20's program accepts (C-01).
        self.assertEqual(rt.gate_script(Path("/s"), "u", "web").count("may-start u;".encode()), 1)
        self.assertNotIn(b"LXC_NAME", rt.gate_script(Path("/s"), "u", ""))

    def test_old_start_check_is_rewritten_and_a_foreign_one_refused(self):
        with fixture_root(self.base), patch.object(rt, "run", self.command):
            a = self.setup_node("source", "lxc", True)
            self.current = a.pool
            a.gate.write_bytes(rt.legacy_gate_script(self.workload))
            a.gate.chmod(0o700)
            a.adopt()
            self.assertEqual(a.gate.read_bytes(), rt.gate_script(a.state, self.workload, "guest"))
            self.assertEqual(a.gate.stat().st_mode & 0o777, 0o700)
            # The two-argument form of development builds is rewritten too, when it names this container.
            a.gate.write_bytes(rt.two_argument_gate_script(a.state, self.workload, "guest"))
            a.install_gate(a.template_bytes)
            self.assertEqual(a.gate.read_bytes(), rt.gate_script(a.state, self.workload, "guest"))
            for foreign in (b"#!/bin/sh\nexit 0\n", rt.two_argument_gate_script(a.state, self.workload, "other"),
                            rt.gate_script(a.state, self.workload, "other")):
                a.gate.write_bytes(foreign)
                with self.assertRaisesRegex(rt.Refusal, "existing hook differs"):
                    a.install_gate(a.template_bytes)
                self.assertEqual(a.gate.read_bytes(), foreign)

    def test_lxc_start_check_is_never_written_under_boot(self):
        # MOS removes the execute permission under /boot at every boot (P-01).
        with fixture_root(self.base), patch.object(rt, "run", self.command):
            with patch.object(rt, "BOOT", self.base / "source" / ".mos-nodecontrol"):
                with self.assertRaisesRegex(rt.Refusal, "Finish setup on a pool"):
                    self.setup_node("source", "lxc", True)
            self.assertEqual(list((self.base / "source" / ".mos-nodecontrol" / "identity" / "authority").iterdir()), [])

    def test_compose(self):
        self.drive("compose")

    def test_lxc_activation_receipt_retry(self):
        self.drive("lxc", interrupt=True)

    def test_compose_activation_receipt_retry(self):
        self.drive("compose", interrupt=True)

    def test_archive_workers(self):
        probe = "import os; print(os.geteuid(), os.getegid()); print(open('/proc/self/status').read())"
        observed = subprocess.check_output([sys.executable, "-I", "-B", "-c", probe],
                                           text=True, **rt.archive_worker_options())
        uid, gid = map(int, observed.splitlines()[0].split())
        self.assertGreater(uid, 0)
        self.assertGreater(gid, 0)
        self.assertRegex(observed, r"NoNewPrivs:\s+1")
        self.assertRegex(observed, r"CapEff:\s+0+\n")

    def test_hostile_namespace(self):
        archive = self.base / "in.tar"
        output = self.base / "out"
        output.mkdir()
        with tarfile.open(archive,"w") as t:
            directory = tarfile.TarInfo(".");directory.type=tarfile.DIRTYPE;t.addfile(directory)
            link = tarfile.TarInfo("link");link.type=tarfile.SYMTYPE;link.linkname=str(self.base);t.addfile(link)
            f = tarfile.TarInfo("link/unexpected");f.size=1;t.addfile(f,io.BytesIO(b"x"))
        subprocess.run(["zstd","-q",str(archive)],check=True)
        with self.assertRaises(rt.Refusal):
            rt.unpack(Path(str(archive)+".zst"),output,1<<20)
        self.assertFalse((self.base/"unexpected").exists())
        self.assertFalse(any(output.iterdir()))


if __name__ == "__main__":
    unittest.main()
