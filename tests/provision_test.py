"""Exercise both sides of GUI LXC preparation with isolated node filesystems."""
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "runtime"))
import provision as p
import runtime as rt


class Provision(unittest.TestCase):
    def test_veth_pair(self):
        self.prepare_pair("veth", "br0")

    def test_macvlan_pair(self):
        self.prepare_pair("macvlan", "eth0")

    def test_mos_notes_cross(self):
        # MOS's description and web-UI link cross; the list position does not.
        notes = ("#container_order=3\n#container_description=  Media server  \n"
                 "#container_description=a later line MOS ignores\n#container_webui=http://[ADDRESS]:8096\n")
        template = self.prepare_pair("veth", "br0", head=notes)
        lines = template.splitlines()
        self.assertEqual(lines[:3], ["#container_description=Media server", "#container_webui=http://[ADDRESS]:8096",
                                     "lxc.include = /usr/share/lxc/config/common.conf"])
        self.assertNotIn("container_order", template)
        self.assertNotIn("later line", template)

    def test_unusable_note_stays_behind(self):
        # A note MOS could not have written is left behind, never a refusal.
        template = self.prepare_pair("veth", "br0", head="#container_description=" + "x" * 300 + "\n"
                                     "#container_description=a later line MOS ignores\n")
        self.assertNotIn("container_description", template)
        self.assertEqual(template.splitlines()[0], "lxc.include = /usr/share/lxc/config/common.conf")

    def test_script_web_link_stays_behind(self):
        # Only an http:// or https:// web link crosses (candidate review C-02); the move goes on without another.
        for link in ("javascript:fetch('/x')", "data:text/html,x"):
            template = self.prepare_pair("veth", "br0", head="#container_description=Media\n#container_webui=" + link + "\n")
            self.assertNotIn("container_webui", template)
            self.assertEqual(template.splitlines()[0], "#container_description=Media")

    def test_notes_validated_on_destination(self):
        base = {"lxc.include": "/usr/share/lxc/config/common.conf", "lxc.net.0.type": "veth",
                "lxc.net.0.link": "br0", "lxc.net.0.hwaddr": "02:00:00:00:00:01"}
        p.validate({**base, "#container_description": "Media server", "#container_webui": "http://[ADDRESS]:8096"})
        for bad in ({"#container_description": "two\nlines"}, {"#container_webui": "x" * 257},
                    {"#container_description": ""}, {"#container_description": " padded"}, {"#container_order": "3"},
                    {"#lxc.net.0.type": "veth"}):
            with self.assertRaises(p.Refusal, msg=str(bad)):
                p.validate({**base, **bad})

    def test_lxc_order_rules(self):
        # The position rules lxc_order relies on (LXC 7.0.0 confile.c; see
        # docs/mos-platform-notes.md). The include comes first, each device's
        # type before its other keys, MOS's notes above everything.
        keys = sorted([*p.FIELDS, *p.NOTES, "lxc.net.1.link", "lxc.net.1.type"], key=p.lxc_order)
        self.assertEqual(keys[:3], ["#container_description", "#container_webui", "lxc.include"])
        for n in (0, 1):
            device = [k for k in keys if k.startswith(f"lxc.net.{n}.")]
            self.assertEqual(device[0], f"lxc.net.{n}.type")
        # Keys whose meaning depends on more than "the last line wins" need more
        # than sorting: list keys append (and an empty value clears the list),
        # lxc.cap.keep and lxc.cap.drop exclude each other, and a second
        # lxc.net.N.type resets that device. Allowing any of them in FIELDS
        # needs lxc_order (and read_fields, which refuses duplicates) changed
        # first; this test fails until then.
        position = ("lxc.cap.", "lxc.mount.", "lxc.idmap", "lxc.cgroup.", "lxc.cgroup2.devices.", "lxc.environment",
                    "lxc.hook.", "lxc.apparmor.raw", "lxc.include")
        self.assertEqual([k for k in p.FIELDS if k.startswith(position)], ["lxc.include"])
        self.assertTrue(all(not k.startswith("lxc.net.") or k.startswith("lxc.net.0.") for k in p.FIELDS))
        self.assertEqual(p.FIELDS["lxc.include"], r"/usr/share/lxc/config/common\.conf", "one include only")

    def prepare_pair(self, kind, parent, head=""):
        original_umask = os.umask(0o077)
        self.addCleanup(os.umask, original_umask)
        with tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"]) as temp:
            root = Path(temp)
            uid, name = str(uuid.uuid4()), "sample"
            interfaces = root / "net"
            device = interfaces / parent
            device.mkdir(parents=True)
            if kind == "veth":
                (device / "bridge").mkdir()
            else:
                (device / "type").write_text("1")
                (device / "flags").write_text("0x1003")
            kernel_check = p.check_lxc_network
            fields = None
            for side in ("source", "destination"):
                pool = root / side
                state, base = pool / ".mos-nodecontrol" / "identity", pool / "lxc"
                state.mkdir(parents=True)
                base.mkdir()
                directory = base / name
                if side == "source":
                    (directory / "rootfs").mkdir(parents=True)
                    text = (head + f"lxc.rootfs.path = dir:{directory}/rootfs\n"
                            "lxc.include = /usr/share/lxc/config/common.conf\n"
                            f"lxc.net.0.type = {kind}\nlxc.net.0.link = {parent}\n"
                            "lxc.net.0.hwaddr = 02:00:00:00:00:01\n")
                    if kind == "macvlan":
                        text += "lxc.net.0.macvlan.mode = bridge\n"
                    (directory / "config").write_text(text)
                    (directory / "config").chmod(0o600)
                q = dict(pool=str(pool), state=str(state), side=side, name=name, id=uid, fields=fields)
                # The folder walk starts at the private temp directory and accepts the
                # fixture pools as mounted (tests/folders_test.py covers the rules).
                native = lambda args, **kw: str(base) if args[0] == "lxc-config" else "ext4"
                with patch.object(p, "run", native), patch.object(p, "pool_base", return_value=base), \
                     patch.object(rt, "SYSTEM_ROOT", root), patch.object(rt, "mount_matches", lambda fd, pool: pool.parent == root), \
                     patch.object(p, "check_lxc_network", lambda f: kernel_check(f, interfaces)):
                    result = p.provision(q)
                    self.assertEqual(result, p.provision(q))
                    self.assertTrue(Path(result["template"]).is_file())
                    if side == "source":
                        self.assertEqual((directory / "config").read_text(), text)
                    else:
                        template = Path(result["template"]).read_text()
                        self.assertIn("lxc.net.0.type = " + kind, template)
                        # LXC needs the device type before its other keys (LR-010:
                        # a macvlan link written first is lost and the start fails).
                        lines = template.splitlines()
                        first = next(line for line in lines if line.startswith("lxc.net.0."))
                        self.assertEqual(first, "lxc.net.0.type = " + kind)
                        if not head:
                            self.assertEqual(lines[0], "lxc.include = /usr/share/lxc/config/common.conf")
                        if kind == "macvlan":
                            self.assertIn("lxc.net.0.macvlan.mode = bridge", template)
                        self.assertFalse((directory / "config").exists())
                        self.assertFalse((directory / "rootfs").exists())
                        (directory / "config").touch()
                        with self.assertRaises(p.Refusal):
                            p.provision(q)
                    fields = result["fields"]
            if head:
                return template
            if kind == "macvlan":
                (device / "flags").write_text("0x1002")
                with self.assertRaisesRegex(p.Refusal, "down"):
                    kernel_check(fields, interfaces)
                with self.assertRaisesRegex(p.Refusal, "Ethernet parent"):
                    kernel_check({**fields, "lxc.net.0.link":"missing"}, interfaces)
                with self.assertRaises(p.Refusal):
                    p.validate({**fields, "lxc.net.0.macvlan.mode":"passthru"})
            with self.assertRaises(p.Refusal):
                p.validate({**fields, "lxc.hook.pre-start": "unexpected"})
            with self.assertRaises(p.Refusal):
                p.validate({**fields, "lxc.net.0.link": "br0\nextra"})


if __name__ == "__main__":
    unittest.main()
