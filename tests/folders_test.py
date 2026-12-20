"""Folder trust on a stock MOS pool (OL-061, D-044).

The tests run unprivileged. Other owners are modelled through the injectable
`runtime.folder_stat` (the descriptor's real fstat with the owner or group
replaced for chosen folders); MOS's `mos` account is modelled as uid 500 through
`runtime.mos_uid`. Modes are real. The walk starts at a private temporary folder
(`runtime.SYSTEM_ROOT`), and only `mount_matches` is replaced, by a check that the
folder is the fixture pool; one test runs the real mount check against a folder.
"""
import contextlib
import hashlib
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "runtime"))
import runtime as rt
import provision
import compose_plan

MOS = 500
STRANGER = 1234


class StockPool(unittest.TestCase):
    def setUp(self):
        original_umask = os.umask(0o077)
        self.addCleanup(os.umask, original_umask)
        tmp = tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"])
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.owners = {}  # path -> (uid or None, gid or None)
        self.pool = self.root / "pool"
        self.workload = str(uuid.uuid4())
        self.build()
        stack = contextlib.ExitStack()
        self.addCleanup(stack.close)
        stack.enter_context(patch.object(rt, "SYSTEM_ROOT", self.root))
        stack.enter_context(patch.object(rt, "mos_uid", lambda: MOS))
        stack.enter_context(patch.object(rt, "folder_stat", self.fake_stat))
        stack.enter_context(patch.object(rt, "mount_matches", lambda fd, pool: pool == self.pool))
        stack.enter_context(patch.object(rt, "run", self.command))
        stack.enter_context(patch.object(provision, "run", self.command))
        stack.enter_context(patch.object(rt, "check_lxc_network", lambda fields: None))
        self.calls = []

    def build(self):
        """The layout MOS 0.6.4 makes (lab, 2026-12-06), with one container and one stack."""
        pool = self.pool
        dirs = {
            pool: (0o755, MOS, MOS),
            pool / "lxc": (0o777, None, 0),
            pool / "lxc" / "guest": (0o770, None, 0),
            pool / "lxc" / "guest" / "rootfs": (0o755, None, 0),
            pool / "lxc" / "other": (0o770, None, 0),
            pool / "lxc" / "other" / "rootfs": (0o755, None, 0),
            pool / "docker": (0o710, None, 0),
            pool / "appdata": (0o777, None, 0),
            pool / "appdata" / "compose_guest": (0o755, None, 0),
            pool / "binddata": (0o755, None, 0),
            pool / rt.PRIVATE: (0o700, None, None),
            pool / rt.PRIVATE / "identity": (0o700, None, None),
            pool / rt.PRIVATE / "identity" / "authority": (0o700, None, None),
            pool / rt.PRIVATE / "transfers": (0o700, None, None),
        }
        for path, (mode, uid, gid) in dirs.items():
            path.mkdir()
            self.owners[path] = (uid, gid)
        for name in ("guest", "other"):
            config = pool / "lxc" / name / "config"
            config.write_text(f"lxc.rootfs.path = dir:{config.parent}/rootfs\nlxc.uts.name = {name}\n"
                              "lxc.include = /usr/share/lxc/config/common.conf\nlxc.net.0.type = veth\n"
                              "lxc.net.0.link = br0\nlxc.net.0.hwaddr = 02:00:00:00:00:0" + ("1" if name == "guest" else "2") + "\n")
        (pool / "appdata" / "compose_guest" / "compose.yaml").write_text("services: {}\n")
        (pool / rt.PRIVATE / "identity" / "template").write_text("services: {}\n")
        (pool / rt.PRIVATE / "identity" / "template-lxc").write_bytes((pool / "lxc" / "guest" / "config").read_bytes())
        for path, (mode, _, _) in dirs.items():
            path.chmod(mode)

    def fake_stat(self, fd):
        st = os.fstat(fd)
        for path, (uid, gid) in self.owners.items():
            try:
                other = os.stat(path, follow_symlinks=False)
            except FileNotFoundError:
                continue
            if (other.st_dev, other.st_ino) == (st.st_dev, st.st_ino):
                fields = list(st[:10])
                fields[4] = st.st_uid if uid is None else uid
                fields[5] = st.st_gid if gid is None else gid
                return os.stat_result(fields)
        return st

    def command(self, args, **kw):
        self.calls.append(args[0])
        if args[0] == "lxc-config":
            return str(self.pool / "lxc")
        if args[0] == "findmnt":
            return "ext4"
        if args[0] == "lxc-info":
            return "RUNNING"
        raise AssertionError(f"unexpected native call {args[0]}")

    def request(self, kind):
        pool, state = self.pool, self.pool / rt.PRIVATE / "identity"
        if kind == "lxc":
            definition = pool / "lxc" / "guest" / "config"
            data = definition.parent / "rootfs"
        else:
            definition = pool / "appdata" / "compose_guest" / "compose.yaml"
            data = pool / "binddata"
        return dict(stagekey=str(uuid.uuid4()), state=str(state), stage=str(pool / rt.PRIVATE / "transfers"), pool=str(pool),
                    grant={}, profile=dict(id=self.workload, name="guest", kind=kind, definition=str(definition), data=str(data),
                                           template=str(state / ("template-lxc" if kind == "lxc" else "template")),
                                           guest=dict(memory_bytes=1, archive_bytes=1, expanded_bytes=1, network="br0", mac="02:00:00:00:00:01")))

    def refused(self, message, kind="lxc"):
        with self.assertRaises(rt.Refusal) as caught:
            rt.Runtime(self.request(kind))
        self.assertEqual(str(caught.exception), message)

    # Accepted: the stock layout.

    def test_stock_layout_is_accepted(self):
        lxc = rt.Runtime(self.request("lxc"))
        compose = rt.Runtime(self.request("compose"))
        lxc.lxc_config(lxc.definition_io.read_bytes())
        lxc.bound()
        compose.bound()
        # MOS's folders are left exactly as MOS made them.
        self.assertEqual(self.pool.stat().st_mode & 0o7777, 0o755)
        self.assertEqual((self.pool / "lxc").stat().st_mode & 0o7777, 0o777)
        self.assertEqual((self.pool / "lxc" / "guest").stat().st_mode & 0o7777, 0o770)

    def test_stock_layout_provisions_both_sides(self):
        q = dict(pool=str(self.pool), state=str(self.pool / rt.PRIVATE / "identity"), side="source", name="guest", id=self.workload, fields=None)
        with patch.object(provision, "pool_base", return_value=self.pool / "lxc"), patch.object(provision, "check_lxc_network", lambda f: None):
            result = provision.provision(q)
            self.assertEqual(Path(result["template"]).parent.stat().st_mode & 0o7777, 0o700)
            q.update(side="destination", name="newguest", id=str(uuid.uuid4()), fields=result["fields"])
            made = provision.provision(q)
        self.assertEqual(Path(made["definition"]).parent.stat().st_mode & 0o7777, 0o700)
        self.assertFalse(Path(made["definition"]).exists())

    def test_group_write_accepted_only_for_group_root(self):
        self.owners[self.pool / "lxc" / "guest"] = (None, STRANGER)
        self.refused(rt.WORKLOAD)

    def test_mode_drift_below_plugin_folder_is_repaired(self):
        identity = self.pool / rt.PRIVATE / "identity"
        identity.chmod(0o750)
        rt.Runtime(self.request("lxc"))
        self.assertEqual(identity.stat().st_mode & 0o7777, 0o700)

    # Refused.

    def test_symlink_at_any_component(self):
        for rel in ("lxc", "lxc/guest", rt.PRIVATE, rt.PRIVATE + "/identity", rt.PRIVATE + "/transfers"):
            with self.subTest(rel):
                path = self.pool / rel
                aside = path.with_name(path.name + ".real")
                path.rename(aside)
                path.symlink_to(aside.name)
                try:
                    self.refused(rt.LINKED)
                finally:
                    path.unlink()
                    aside.rename(path)
        # The pool itself, reached through a link.
        self.pool.rename(self.root / "elsewhere")
        self.pool.symlink_to("elsewhere")
        self.refused(rt.LINKED)

    def test_container_swapped_between_check_and_use(self):
        held = rt.Runtime(self.request("lxc"))
        base = self.pool / "lxc"
        (base / "guest").rename(base / "guest.moved")
        (base / "other").rename(base / "guest")
        self.calls.clear()
        with self.assertRaises(rt.Refusal) as caught:
            held.native(["lxc-stop", "-n", "guest", "-t", "60"])
        self.assertEqual(str(caught.exception), rt.CHANGED)
        self.assertEqual(self.calls, [])  # the native tool never ran
        # Nothing was moved out of either container.
        self.assertTrue((base / "guest" / "config").is_file())
        self.assertTrue((base / "guest.moved" / "config").is_file())

    def test_data_swapped_between_check_and_rename(self):
        held = rt.Runtime(self.request("compose"))
        (self.pool / "binddata").rename(self.pool / "binddata.moved")
        (self.pool / "binddata").mkdir()
        target = held.file("data")
        with self.assertRaises(rt.Refusal) as caught:
            held.tree.rename(held.data_io, target, held.data_identity)
        self.assertEqual(str(caught.exception), rt.CHANGED)
        self.assertFalse(target.exists())
        self.assertTrue((self.pool / "binddata").is_dir())

    def test_container_owned_by_another_uid(self):
        self.owners[self.pool / "lxc" / "guest"] = (STRANGER, 0)
        self.refused(rt.WORKLOAD)

    def test_other_writable_container(self):
        (self.pool / "lxc" / "guest").chmod(0o777)
        self.refused(rt.WORKLOAD)

    def test_state_folder_not_owned_by_root(self):
        self.owners[self.pool / rt.PRIVATE / "identity"] = (STRANGER, STRANGER)
        self.refused(rt.PRIVATE_FOLDER)

    def test_planted_plugin_folder(self):
        private = self.pool / rt.PRIVATE
        with self.subTest("owned by another identity"):
            self.owners[private] = (MOS, MOS)
            self.refused(rt.PRIVATE_FOLDER)
            self.owners[private] = (None, None)
        with self.subTest("a root folder with another mode is never repaired"):
            private.chmod(0o755)
            self.refused(rt.PRIVATE_FOLDER)
            self.assertEqual(private.stat().st_mode & 0o7777, 0o755)

    def test_mount_point_is_not_the_selected_pool(self):
        # The real check: the fixture pool is a folder, not the root of a mount.
        with patch.object(rt, "mount_matches", REAL_MOUNT_MATCHES):
            self.refused(rt.NOT_MOUNTED)

    def test_mount_point_owner_and_mode(self):
        with self.subTest("owned by an identity other than root or MOS"):
            self.owners[self.pool] = (STRANGER, STRANGER)
            self.refused(rt.MOUNT)
            self.owners[self.pool] = (MOS, MOS)
        with self.subTest("group-writable"):
            self.pool.chmod(0o775)
            self.refused(rt.MOUNT)

    def test_base_owned_by_another_uid(self):
        self.owners[self.pool / "lxc"] = (MOS, 0)
        self.refused(rt.BASE)

    def test_folder_above_the_pool_keeps_the_old_rule(self):
        self.root.chmod(0o770)
        self.refused(rt.SYSTEM)

    def test_lxc_folder_must_be_the_one_lxc_uses(self):
        (self.pool / "lxc2").mkdir()
        with patch.object(rt, "run", lambda args, **kw: str(self.pool / "lxc2")):
            with self.assertRaisesRegex(rt.Refusal, "directory-backed LXC"):
                rt.Runtime(self.request("lxc"))

    def test_plugin_folders_are_created_only_below_the_state_folder(self):
        tree = rt.Tree(self.pool)
        with self.assertRaisesRegex(rt.Refusal, "only plugin folders"):
            tree.open(self.pool / "newfolder", create=True)
        with self.assertRaisesRegex(rt.Refusal, "only plugin folders"):
            tree.open(self.pool / rt.PRIVATE / "fresh", create=True)
        made = tree.open(self.pool / rt.PRIVATE / "identity" / "templates", create=True)
        self.assertEqual(os.fstat(made.fd).st_mode & 0o7777, 0o700)

    def source_plan(self, paths, *, discover=True, data="", other=None, readonly=False, running=True):
        q = dict(name="guest", id=self.workload, pool=str(self.pool), appdata=str(self.pool / "appdata"),
                 side="source", state=str(self.pool / rt.PRIVATE / "identity"), data=data, discover=discover,
                 digest=hashlib.sha256(b"services: {}\n").hexdigest())
        mounts = [dict(type="bind", source=str(path), target=f"/data{i}", read_only=readonly)
                  for i, path in enumerate(paths)]
        web = dict(image="example/app@sha256:" + "2" * 64,
                   volumes=mounts + [dict(type="volume", source="db", target="/db")])
        model = dict(services={"web": web}, volumes={"db": {}})
        member = dict(Id="member", Config={"Labels": {"com.docker.compose.service": "web"}},
                      State={"Running": running}, Mounts=[dict(Type="bind", Source=m["source"],
                      Destination=m["target"], RW=not readonly) for m in mounts])

        def command(args, **kw):
            if args[0] == "findmnt":
                return "ext4"
            if "config" in args:
                return json.dumps(model)
            if args[1] == "ps":
                return "member" if "--filter" in args or not other else "member\nother"
            if args[1] == "inspect":
                return json.dumps([member if args[2] == "member" else dict(Id="other", Mounts=[other])])
            if args[1:3] == ["volume", "inspect"]:
                return json.dumps([dict(Options={"device": str(self.pool / "binddata")})])
            if args[1:3] == ["image", "inspect"]:
                return ""
            self.fail(args)
        with patch.object(compose_plan, "run", command):
            return compose_plan.plan(q)

    def test_compose_suggest_exact_bind_only_during_planning(self):
        data = self.pool / "binddata"
        found = self.source_plan([data, data])
        self.assertEqual(found["data"], str(data))
        self.assertEqual(found["spec"]["services"]["web"]["volumes"][0]["source"], ".")
        self.assertNotIn(str(data), json.dumps(found["spec"]))
        self.assertEqual(found, self.source_plan([data, data], discover=False, data="binddata"))
        with self.assertRaises(rt.Refusal):
            self.source_plan([data], discover=False)
        self.assertEqual(self.source_plan([])["data"], str(self.pool / "nodecontrol-apps" / self.workload))

    def test_compose_no_guess_for_ambiguous_or_unverified_binds(self):
        data = self.pool / "binddata"
        alias = self.pool / "alias"
        alias.symlink_to(data)
        for name in ("one", "two"):
            (data / name).mkdir()
        for paths, opts in [([data / "one", data / "two"], {}), ([data], {"readonly": True}),
                            ([data], {"running": False}), ([alias], {}), ([self.pool], {}),
                            ([self.pool / "appdata"], {}), ([self.pool / "lxc"], {}),
                            ([self.pool / "docker"], {}), ([self.pool / rt.PRIVATE], {}), ([self.root], {})]:
            with self.subTest(paths=paths, opts=opts), self.assertRaises(rt.Refusal):
                self.source_plan(paths, **opts)
        # Explicit mapping still works for a dedicated parent.
        self.assertEqual(self.source_plan([data / "one", data / "two"], data="binddata")["data"], str(data))

    def test_compose_shared_folder_refused_before_redeployment(self):
        data = self.pool / "binddata"
        for path in (data, data / "child", self.pool):
            for explicit in ("", "binddata"):
                with self.subTest(path=path, explicit=explicit), self.assertRaisesRegex(rt.Refusal, "shares"):
                    self.source_plan([data], data=explicit, discover=not explicit,
                                     other=dict(Type="bind", Source=str(path)))

        with self.assertRaisesRegex(rt.Refusal, "shares"):
            self.source_plan([data], other=dict(Type="volume", Source=str(self.pool / "other"), Name="external"))

    def test_compose_mounted_parent_data_and_children_refused(self):
        data = self.pool / "apps" / "data"
        for mount in (data.parent, data, data / "child"):
            with patch.object(Path, "read_text", return_value=f"1 2 0:1 / {mount} rw"):
                with self.assertRaisesRegex(rt.Refusal, "mounted"):
                    compose_plan.check_bind_mounts(self.pool, data)

    def plan_destination(self):
        spec = {"services": {"web": {"image": "example/app@sha256:" + "2" * 64,
                                     "volumes": [{"type": "volume", "source": "db", "target": "/db", "read_only": False}]}},
                "volumes": ["db"]}
        q = dict(name="guest", id=self.workload, pool=str(self.pool), appdata=str(self.pool / "appdata"), side="destination",
                 state=str(self.pool / rt.PRIVATE / "identity"), spec=spec)
        with patch.object(compose_plan, "run", lambda args, **kw: "ext4" if args[0] == "findmnt" else ""):
            return compose_plan.plan(q)

    def test_compose_destination_on_stock_appdata(self):
        self.assertIn("compose_guest", self.plan_destination()["definition"])

    def test_compose_destination_before_mos_registers_the_project(self):
        project = self.pool / "appdata" / "compose_guest"
        (project / "compose.yaml").unlink()
        project.rmdir()
        self.assertIn("compose_guest", self.plan_destination()["definition"])
        self.assertFalse(project.exists())

    def test_compose_appdata_owned_by_another_uid(self):
        self.owners[self.pool / "appdata"] = (MOS, MOS)
        with self.assertRaises(rt.Refusal) as caught:
            self.plan_destination()
        self.assertEqual(str(caught.exception), rt.BASE)


REAL_MOUNT_MATCHES = rt.mount_matches


if __name__ == "__main__":
    unittest.main()
