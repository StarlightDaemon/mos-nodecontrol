"""MOS's comment notes on an LXC container cross a move as one plain line each."""
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "runtime"))
import provision as p

BASE = {"lxc.include": "/usr/share/lxc/config/common.conf", "lxc.net.0.type": "veth",
        "lxc.net.0.link": "br0", "lxc.net.0.hwaddr": "02:00:00:00:00:01"}


class Notes(unittest.TestCase):
    def test_no_character_that_splits_a_line(self):
        # Every character str.splitlines() breaks at must be refused, so a note
        # written on the destination is read back there as one comment line.
        for ch in "\n\r\x0b\x0c\x1c\x1d\x1e\x85  ":
            value = "x" + ch + "lxc.net.0.link = evil"
            self.assertNotEqual(len(value.splitlines()), 0)
            for key in p.NOTES:
                with self.assertRaises(p.Refusal, msg=repr(ch)):
                    p.validate({**BASE, key: value})

    def test_plain_text_and_other_scripts_pass(self):
        for value in ("Media server", "Jellyfin · Mediathek", "http://[IP]:8096/web/", "a=b; c=d", "x" * 256):
            p.validate({**BASE, "#container_description": value, "#container_webui": value})

    def test_too_long_or_c1_refused(self):
        for value in ("x" * 257, "a\x9bb", "a\x7fb", "a\tb"):
            with self.assertRaises(p.Refusal, msg=repr(value)):
                p.validate({**BASE, "#container_description": value})


if __name__ == "__main__":
    unittest.main()
