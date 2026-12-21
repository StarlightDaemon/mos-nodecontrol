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
# What the fixture saw, in order: ("limit",) each time preparation capped the
# address space. The real cap would stay on the test process (OL-081).
EVENTS = []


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
    stack.enter_context(patch.object(rt, "limit_address_space", lambda: EVENTS.append(("limit",))))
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

    def setup_node(self, label, kind, source, request_only=False, separate=False):
        pool = self.base / label
        self.current = pool
        state_pool = self.base / (label + "-plugin") if separate else pool
        state = state_pool / ".mos-nodecontrol" / "identity"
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
        if separate:
            req["state_pool"] = str(state_pool)
        return req if request_only else rt.Runtime(req)

    def test_separate_lxc_pool_move_with_interruption(self):
        self.drive("lxc", interrupt=True, separate=True)

    def test_state_pool_cannot_be_substituted(self):
        with fixture_root(self.base), patch.object(rt, "run", self.command):
            req = self.setup_node("native", "lxc", True, request_only=True, separate=True)
            plugin = Path(req["state_pool"])
            for invalid in (self.base, self.current / "nested", self.base / "other"):
                with self.assertRaises(rt.Refusal):
                    rt.Runtime(dict(req, state_pool=str(invalid)))
            moved = self.base / "replacement"
            plugin.rename(moved)
            plugin.symlink_to(moved)
            with self.assertRaises(rt.Refusal):
                rt.Runtime(req)
            self.assertTrue(self.running[str(self.current)])
            self.assertNotIn("lxc.hook", Path(req["profile"]["definition"]).read_text())

    def test_readonly_placement_without_runtime_lock(self):
        with fixture_root(self.base), patch.object(rt, "run", self.command):
            for kind in ("lxc", "compose"):
                req = self.setup_node(kind, kind, False, request_only=True)
                stage = Path(req.pop("stage"))
                lock = stage / (self.workload + ".runtime-lock")
                pool = self.current
                fd = os.open(pool, rt.OPEN_FOLDER)
                self.addCleanup(os.close, fd)
                req["poolfd"] = fd
                before = set(pool.rglob("*"))
                runtime = rt.Runtime(req)
                self.assertTrue(rt.preview_operation(runtime, "target_check")["mounted"])
                self.assertEqual(before, set(pool.rglob("*")))
                self.assertFalse(lock.exists())
                with self.assertRaisesRegex(rt.Refusal, "cannot change"):
                    rt.preview_operation(runtime, "activate")
                with self.assertRaisesRegex(rt.Refusal, "cannot create"):
                    runtime.tree.open(stage / "new", create=True)
                with lock.open("xb") as held:
                    rt.fcntl.flock(held, rt.fcntl.LOCK_EX)
                    with self.assertRaisesRegex(rt.Refusal, "in progress"):
                        rt.preview_operation(runtime, "target_check")
                self.assertTrue(rt.preview_operation(runtime, "target_check")["mounted"])
                lock.unlink()
                stage.chmod(0o750)
                with self.assertRaises(rt.Refusal):
                    rt.Runtime(req)
                self.assertEqual(stage.stat().st_mode & 0o777, 0o750)
                stage.rmdir()
                if kind == "lxc":
                    self.assertTrue(rt.preview_operation(rt.Runtime(req), "target_check")["mounted"])
                else:
                    with self.assertRaisesRegex(rt.Refusal, "transfer folder"):
                        rt.Runtime(req)
                self.assertFalse(stage.exists())
                other = os.open(self.base, rt.OPEN_FOLDER)
                self.addCleanup(os.close, other)
                with self.assertRaises(rt.Refusal):
                    rt.Runtime(dict(req, poolfd=other))

    def drive(self, kind, interrupt=False, separate=False):
        # Project worktrees on the test host have shared writable ancestors, and the
        # fixture pools are folders, not mounts. The folder walk starts at our private
        # temp directory and accepts the two fixture pools as mounted; every folder on
        # them is opened and checked by the production rules (tests/folders_test.py).
        with fixture_root(self.base), patch.object(rt,"run",self.command):
            a = self.setup_node("source",kind,True,separate=separate)
            b = self.setup_node("destination",kind,False,separate=separate)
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
            if separate:
                self.assertTrue(a.gate_name.is_file())
                self.assertIn(str(a.gate_name), a.definition.read_text())
                self.assertFalse((a.pool / ".mos-nodecontrol" / "identity").exists())
                self.assertFalse((a.state.parent / "transfers").exists())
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

    # MOS's LXC snapshots (OL-070, D-086): `snaps/` beside config and rootfs.
    def add_snapshot(self, node, name="snap0"):
        snap = node.definition.parent / "snaps" / name
        (snap / "rootfs").mkdir(parents=True)
        (snap / "rootfs" / "value").write_bytes(b"old copy")
        # Taken before preparation: no start check in its config.
        (snap / "config").write_text(f"lxc.rootfs.path = dir:{snap / 'rootfs'}\nlxc.net.0.hwaddr = 02:00:00:00:00:01\n")
        (snap / "ts").write_text("2026-12-01")
        return snap

    def startable_left(self, node):
        """Configs left under the container's folder in LXC's path that have no start check."""
        folder = node.definition.parent
        return [p for p in folder.rglob("config") if p.is_file() and "lxc.hook.pre-start" not in p.read_text()] if folder.exists() else []

    def move_lxc(self, a, b, grant, crash=None):
        """One LXC move from a to b with the runtime steps in order; `crash`
        names a step after which the quarantine is interrupted once."""
        self.current = a.pool
        a.adopt()
        if crash == "before-snapshots":
            original = a.retain_snapshots
            def interrupted():
                raise OSError("simulated crash before the snapshots move")
            a.retain_snapshots = interrupted
            with self.assertRaises(OSError):
                a.quarantine()
            a.retain_snapshots = original
            self.assertTrue((a.definition.parent / "snaps").is_dir(), "the snapshots are still in place after the crash")
        a.quarantine(); a.quarantine()
        a.export()
        grant["sha256"] = hashlib.sha256(a.file("archive").read_bytes()).hexdigest()
        self.current = b.pool
        shutil.copyfile(a.file("archive"), b.file("incoming"))
        with b.file("incoming").open("rb") as verified:
            b.archive_fd = verified.fileno()
            b.prepare()
        if grant.get("keep_stopped"):
            with self.assertRaisesRegex(rt.Refusal, "activation differs"):
                b.activate()
            b.install_stopped()
            b.install_stopped()
            self.assertFalse(self.running[str(b.pool)])
        else:
            b.activate()
            self.assertTrue(self.running[str(b.pool)])
        self.assertFalse(self.running[str(a.pool)])

    def test_stopped_lxc_data_moves_without_any_start_or_stop(self):
        self.grant["keep_stopped"] = True
        def command(args, **kwargs):
            self.assertNotIn(args[0], ("lxc-start", "lxc-stop", "lxc-wait"))
            return self.command(args, **kwargs)
        with fixture_root(self.base), patch.object(rt, "run", command):
            a = self.setup_node("source", "lxc", True)
            b = self.setup_node("destination", "lxc", False)
            self.running[str(a.pool)] = False
            (a.data / "stopped-data").write_bytes(b"preserve me")
            self.move_lxc(a, b, self.grant)
            self.assertEqual((b.data / "stopped-data").read_bytes(), b"preserve me")
            self.assertIn(b"lxc.hook.pre-start", b.definition.read_bytes())
            self.assertEqual(b.file("activated").read_text(), self.grant["sha256"])
            self.assertFalse(a.definition.exists())

    def test_stopped_grant_refuses_autostart_and_unexpected_running_source(self):
        self.grant["keep_stopped"] = True
        with fixture_root(self.base), patch.object(rt, "run", self.command):
            a = self.setup_node("source", "lxc", True)
            self.current = a.pool
            with self.assertRaisesRegex(rt.Refusal, "disable autostart"):
                a.lxc_config(a.template_bytes + b"\nlxc.start.auto = 1\n")
            a.adopt()
            with self.assertRaisesRegex(rt.Refusal, "no longer has the reviewed stopped state"):
                a.quarantine()
            self.assertTrue(self.running[str(a.pool)])
            self.assertTrue(a.definition.exists())

    def runtime_for(self, pool, grant, key):
        state = pool / ".mos-nodecontrol" / "identity"
        definition = pool / "lxc" / "guest" / "config"
        req = dict(stagekey=key, state=str(state), stage=str(pool / ".mos-nodecontrol" / "transfers"), pool=str(pool), grant=grant,
                   profile=dict(id=self.workload, name="guest", kind="lxc", definition=str(definition), data=str(definition.parent / "rootfs"),
                                template=str(state / "template"), guest=dict(memory_bytes=100, archive_bytes=32 << 20, expanded_bytes=32 << 20,
                                network="guestnet", mac="02:00:00:00:00:01")))
        return rt.Runtime(req)

    def test_lxc_snapshots_go_with_the_retained_data(self):
        for crash in (None, "before-snapshots"):
            self.base = Path(tempfile.mkdtemp(dir=self.tmp.name))
            with self.subTest(crash=crash), fixture_root(self.base), patch.object(rt, "run", self.command):
                if True:
                    a = self.setup_node("source", "lxc", True)
                    b = self.setup_node("destination", "lxc", False)
                    snap = self.add_snapshot(a)
                    self.assertIn(snap / "config", self.startable_left(a), "the fixture's snapshot could start")
                    self.move_lxc(a, b, self.grant, crash)
                    self.assertFalse((a.definition.parent / "snaps").exists())
                    self.assertEqual(self.startable_left(a), [], "nothing startable without the start check is left on the source")
                    kept = a.file("snaps")
                    self.assertEqual((kept / "snap0" / "rootfs" / "value").read_bytes(), b"old copy")
                    self.assertFalse(snap.exists())
                    self.assertFalse((b.definition.parent / "snaps").exists(), "snapshots do not travel")

    def test_lxc_snapshots_after_a_move_away_and_back(self):
        with fixture_root(self.base), patch.object(rt, "run", self.command):
            a = self.setup_node("source", "lxc", True)
            b = self.setup_node("destination", "lxc", False)
            self.add_snapshot(a)
            first = dict(self.grant)
            self.move_lxc(a, b, first)
            # Back to the first server under a new transaction.
            back = {"transaction": str(uuid.uuid4()), "workload": self.workload, "sha256": ""}
            self.current = b.pool
            b2 = self.runtime_for(b.pool, back, back["transaction"])
            self.current = a.pool
            a2 = self.runtime_for(a.pool, back, back["transaction"])
            a2.target_check()
            self.move_lxc(b2, a2, back)
            self.assertEqual(self.startable_left(a2), [])
            self.assertFalse((a.definition.parent / "snaps").exists(), "the old snapshots are not brought back by themselves")
            self.assertTrue(a.file("snaps").exists(), "they stay with the first move's retained data")
            self.assertFalse(b2.file("snaps").exists(), "the second source had no snapshots")

    def test_lxc_snaps_link_is_refused_before_anything_stops(self):
        with fixture_root(self.base), patch.object(rt, "run", self.command):
            a = self.setup_node("source", "lxc", True)
            elsewhere = self.base / "elsewhere"
            elsewhere.mkdir()
            (a.definition.parent / "snaps").symlink_to(elsewhere)
            self.current = a.pool
            with self.assertRaisesRegex(rt.Refusal, "snaps entry is a link or not a folder"):
                a.source_check()
            with self.assertRaisesRegex(rt.Refusal, "snaps entry is a link or not a folder"):
                a.quarantine()
            self.assertTrue(self.running[str(a.pool)], "refused before the container was stopped")
            self.assertTrue(a.data.is_dir() and a.definition.exists())
            self.assertTrue(elsewhere.is_dir())

    def test_lxc_snapshots_stay_when_the_move_is_refused_before_the_fence(self):
        with fixture_root(self.base), patch.object(rt, "run", self.command):
            a = self.setup_node("source", "lxc", True)
            self.add_snapshot(a)
            self.current = a.pool
            a.guest["expanded_bytes"] = 1024
            with self.assertRaisesRegex(rt.Refusal, "increase storage limits"):
                a.quarantine()
            self.assertTrue((a.definition.parent / "snaps" / "snap0" / "config").exists())
            self.assertFalse(a.file("snaps").exists())
            self.assertTrue(self.running[str(a.pool)])

    def archive_limit_order(self, kind):
        """OL-081: the Docker client is a Go program and dies with exit status 2 under
        the 1 GiB cap about one run in twelve. Preparation must cap the address space
        only when its Docker and Compose commands are done, and before it unpacks."""
        go_programs = ("docker", "docker-compose")
        del EVENTS[:]
        command, prepare, unpack = self.command, rt.Runtime.prepare, rt.unpack

        def recorded(args, **kw):
            EVENTS.append(("run", args[0]))
            return command(args, **kw)

        def spanned(runtime):
            EVENTS.append(("prepare",))
            try:
                return prepare(runtime)
            finally:
                EVENTS.append(("prepared",))

        def unpacking(*args, **kw):
            EVENTS.append(("unpack",))
            return unpack(*args, **kw)

        self.command = recorded
        with patch.object(rt.Runtime, "prepare", spanned), patch.object(rt, "unpack", unpacking):
            self.drive(kind)
        spans, start = [], None
        for index, event in enumerate(EVENTS):
            if event == ("prepare",):
                start = index
            elif event == ("prepared",):
                spans.append(EVENTS[start + 1:index])
        unpacked = [span for span in spans if ("unpack",) in span]
        self.assertTrue(unpacked)
        for span in spans:
            if span not in unpacked:
                # A repeated preparation returns at its receipt and caps nothing.
                self.assertNotIn(("limit",), span)
                continue
            self.assertEqual(span.count(("limit",)), 1)
            limit = span.index(("limit",))
            self.assertEqual(span.index(("unpack",)), limit + 1)
            after = [event[1] for event in span[limit:] if event[0] == "run"]
            self.assertFalse([name for name in after if name in go_programs], after)
            if kind == "compose":
                before = [event[1] for event in span[:limit] if event[0] == "run"]
                self.assertIn("docker", before)

    def test_compose_archive_limit_is_set_after_the_docker_commands(self):
        self.archive_limit_order("compose")

    def test_lxc_archive_limit_is_set_just_before_unpacking(self):
        self.archive_limit_order("lxc")

    def test_preparation_starts_without_the_archive_limit(self):
        calls = []

        class Stop(Exception):
            pass

        def refuse(request):
            raise Stop

        with patch.object(rt, "Runtime", refuse), patch.object(rt.resource, "setrlimit", lambda *a: calls.append(a)), \
                patch.object(rt, "limit_address_space", lambda: calls.append("limit")), \
                patch.object(sys, "argv", ["runtime.py", "prepare"]), patch.object(sys, "stdin", io.StringIO("{}")):
            with self.assertRaises(Stop):
                rt.main()
        self.assertEqual(calls, [])

    def test_the_archive_limit_is_one_gibibyte_and_inherited(self):
        script = (
            "import importlib.util, resource, subprocess, sys\n"
            "spec = importlib.util.spec_from_file_location('nc_runtime', sys.argv[1])\n"
            "rt = importlib.util.module_from_spec(spec); spec.loader.exec_module(rt)\n"
            "rt.limit_address_space()\n"
            "print(*resource.getrlimit(resource.RLIMIT_AS))\n"
            "print(subprocess.run(['sh', '-c', 'ulimit -v'], capture_output=True, text=True).stdout.strip())\n")
        out = subprocess.run([sys.executable, "-I", "-B", "-c", script, str(Path(rt.__file__).resolve())],
                             capture_output=True, text=True, timeout=60)
        self.assertEqual(out.returncode, 0, out.stderr)
        self.assertEqual(out.stdout.split(), [str(1024**3), str(1024**3), str(1024**2)])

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
