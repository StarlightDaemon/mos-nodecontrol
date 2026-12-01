"""Run the guest-side installer against a private plugin store and a simulated MOS."""
import base64
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]


class Installer(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"])
        self.addCleanup(temp.cleanup)
        self.base = Path(temp.name)
        self.bin = self.base / "bin"
        self.bin.mkdir()
        self.store = self.base / "plugins" / "nodecontrol"
        (self.base / "run").mkdir()
        (self.base / "release").write_text('{"version":"0.6.3","channel":"stable"}')
        for name, body in {
            "id": "echo 0",
            "dpkg": """
case "$1" in
  --print-architecture) echo amd64 ;;
  --compare-versions) exec /usr/bin/dpkg --compare-versions "$2" "$3" "$4" ;;
  -i) cat "$2" > "$LAB/installed" ;;
  *) exit 2 ;;
esac""",
            "nodecontrol-ctl": """
version=$(cat "$LAB/installed") || exit 1
if [[ $version == "$FAIL_VERSION" ]]; then exit 1; fi
identity=node-one
if [[ $version == "$CHANGE_ID" ]]; then identity=node-other; fi
jq -n --arg v "$version" --arg id "$identity" '{plugin_version:$v,node_id:$id,public_key_fingerprint:$id}'""",
            "sleep": ":",
        }.items():
            tool = self.bin / name
            tool.write_text("#!/bin/bash\nset -eu\n" + body + "\n")
            tool.chmod(0o700)

    def install(self, version, **options):
        deb = f"mos-nodecontrol_{version}_amd64.deb"
        files = {"template.json": json.dumps({"version":version}), "settings.json": '{"logPool":""}',
                 f"{version}/{deb}": version,
                 f"{version}/{deb}.md5": hashlib.md5(version.encode()).hexdigest() + "  " + deb,
                 f"{version}/functions": "plugin_update() { return 0; }"}
        raw = io.BytesIO()
        with tarfile.open(fileobj=raw, mode="w:gz") as archive:
            for name, value in files.items():
                entry = tarfile.TarInfo("nodecontrol/" + name)
                entry.size = len(value.encode())
                archive.addfile(entry, io.BytesIO(value.encode()))
        payload = raw.getvalue()
        script = (ROOT / "packaging/windows/install.sh.in").read_text()
        replacements = {"/boot/optional/plugins": self.store.parent, "/etc/mos-release.json": self.base / "release",
                        "/run/mos-nodecontrol-install": self.base / "run/mos-nodecontrol-install",
                        "/usr/bin/plugins/nodecontrol-ctl": self.bin / "nodecontrol-ctl", "@VERSION@": version,
                        "@ARCHIVE@": base64.b64encode(payload).decode(), "@SHA256@": hashlib.sha256(payload).hexdigest()}
        for key, value in replacements.items():
            script = script.replace(key, str(value))
        env = {"PATH": str(self.bin) + ":" + os.defpath, "LAB": str(self.base),
               "FAIL_VERSION": "", "CHANGE_ID": "", **options}
        return subprocess.run(["bash", "-s"], input=script, cwd=self.base, env=env, text=True,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=15)

    def test_upgrade_retry_and_rollback(self):
        result = self.install("0.1.0")
        self.assertEqual(result.returncode, 0, result.stdout)
        settings = self.store / "settings.json"
        settings.write_text('{"logPool":"my-pool"}')
        for options in ({"FAIL_VERSION":"0.2.0"}, {"CHANGE_ID":"0.2.0"}):
            result = self.install("0.2.0", **options)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("Restored the previous installed package", result.stdout)
            self.assertEqual((self.base / "installed").read_text(), "0.1.0")
            self.assertFalse((self.store / "0.2.0").exists())
            self.assertEqual(json.loads((self.store / "template.json").read_text())["version"], "0.1.0")
            self.assertEqual(list(self.store.glob(".install.*")), [])
        for _ in range(2):
            result = self.install("0.2.0")
            self.assertEqual(result.returncode, 0, result.stdout)
            self.assertEqual(json.loads(settings.read_text())["logPool"], "my-pool")
            self.assertEqual((self.base / "installed").read_text(), "0.2.0")
        result = self.install("0.1.0")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("newer version", result.stdout)
        self.assertEqual((self.base / "installed").read_text(), "0.2.0")


if __name__ == "__main__":
    unittest.main()
