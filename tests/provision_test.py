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

    def prepare_pair(self, kind, parent):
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
                    text = (f"lxc.rootfs.path = dir:{directory}/rootfs\n"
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
                        self.assertEqual(lines[0], "lxc.include = /usr/share/lxc/config/common.conf")
                        if kind == "macvlan":
                            self.assertIn("lxc.net.0.macvlan.mode = bridge", template)
                        self.assertFalse((directory / "config").exists())
                        self.assertFalse((directory / "rootfs").exists())
                        (directory / "config").touch()
                        with self.assertRaises(p.Refusal):
                            p.provision(q)
                    fields = result["fields"]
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
