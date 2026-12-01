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


class Provision(unittest.TestCase):
    def test_pair(self):
        with tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"]) as temp:
            root = Path(temp)
            uid, name = str(uuid.uuid4()), "sample"
            fields = None
            for side in ("source", "destination"):
                pool = root / side
                state, base = pool / "state", pool / "lxc"
                state.mkdir(parents=True)
                base.mkdir()
                directory = base / name
                if side == "source":
                    (directory / "rootfs").mkdir(parents=True)
                    text = (f"lxc.rootfs.path = dir:{directory}/rootfs\n"
                            "lxc.include = /usr/share/lxc/config/common.conf\n"
                            "lxc.net.0.type = veth\nlxc.net.0.link = br0\n"
                            "lxc.net.0.hwaddr = 02:00:00:00:00:01\n")
                    (directory / "config").write_text(text)
                    (directory / "config").chmod(0o600)
                q = dict(pool=str(pool), state=str(state), side=side, name=name, id=uid, fields=fields)
                with patch.object(p, "run", return_value="ext4"), patch.object(p, "pool_base", return_value=base), \
                     patch.object(p, "has_bridge", return_value=True), patch.object(p, "trusted_parent"):
                    result = p.provision(q)
                    self.assertEqual(result, p.provision(q))
                    self.assertTrue(Path(result["template"]).is_file())
                    if side == "source":
                        self.assertEqual((directory / "config").read_text(), text)
                    else:
                        self.assertFalse((directory / "config").exists())
                        self.assertFalse((directory / "rootfs").exists())
                        (directory / "config").touch()
                        with self.assertRaises(p.Refusal):
                            p.provision(q)
                    fields = result["fields"]
            with self.assertRaises(p.Refusal):
                p.validate({**fields, "lxc.hook.pre-start": "unexpected"})
            with self.assertRaises(p.Refusal):
                p.validate({**fields, "lxc.net.0.link": "br0\nextra"})


if __name__ == "__main__":
    unittest.main()
