"""MOS's comment notes on an LXC container cross a move as one plain line each."""
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "runtime"))
import provision as p

BASE = {"lxc.include": "/usr/share/lxc/config/common.conf", "lxc.net.0.type": "veth",
        "lxc.net.0.link": "br0", "lxc.net.0.hwaddr": "02:00:00:00:00:01"}


class Notes(unittest.TestCase):
    def test_review_checks_the_exact_bytes_before_parsing(self):
        with patch.object(p, "private_file", return_value=b"changed secret value") as read:
            with self.assertRaisesRegex(p.Refusal, "reviewed LXC configuration changed"):
                p.read_fields("config", "guest", None, None, "0" * 64)
            read.assert_called_once_with("config")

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
        for value in ("Media server", "Jellyfin · Mediathek", "http://[ADDRESS]:8096/web/", "a=b; c=d", "x" * 256):
            p.validate({**BASE, "#container_description": value})
        for link in ("http://[ADDRESS]:8096/web/", "http://[IP]:8096/web/", "https://media.example/x?a=1&b=2#top", "http://10.0.0.5:8080", "https://[fd00::5]:8443/"):
            p.validate({**BASE, "#container_webui": link})

    def test_web_link_is_http_or_https_only(self):
        # MOS opens the link with window.open on the destination (candidate review C-02).
        bad = ("javascript:alert(1)", "JavaScript:alert(1)", "data:text/html,<b>x</b>", "vbscript:x", "file:///etc/passwd",
               "Media server", "http://a b", "http://x\"onmouseover", "http://<x>", "//example/x", "http://" + "x" * 249)
        for link in bad:
            with self.assertRaises(p.Refusal, msg=link):
                p.validate({**BASE, "#container_webui": link})
            # The destination drops such a link instead of refusing the move.
            self.assertEqual(p.validate(p.carried_notes({**BASE, "#container_webui": link, "#container_description": "Media"})),
                             {**BASE, "#container_description": "Media"})
        self.assertEqual(p.carried_notes({**BASE, "#container_webui": "http://[ADDRESS]:80"})["#container_webui"], "http://[ADDRESS]:80")

    def test_too_long_or_c1_refused(self):
        for value in ("x" * 257, "a\x9bb", "a\x7fb", "a\tb"):
            with self.assertRaises(p.Refusal, msg=repr(value)):
                p.validate({**BASE, "#container_description": value})


if __name__ == "__main__":
    unittest.main()
