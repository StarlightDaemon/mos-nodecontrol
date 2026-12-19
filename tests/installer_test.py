"""Run the guest-side installer against a private plugin store and a simulated MOS."""
import base64
import hashlib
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
import zipfile


ROOT = Path(__file__).resolve().parents[1]


class InstallerBuilders(unittest.TestCase):
    def test_only_embed_the_matching_amd64_archive(self):
        with tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"]) as tmp:
            root = Path(tmp)
            (root / "VERSION").write_text("0.1.0")
            (root / "dist").mkdir()
            (root / "packaging/windows").mkdir(parents=True)
            for name in ("build-installer.py", "windows/build.py", "windows/install.sh.in", "windows/Install.cmd"):
                shutil.copyfile(ROOT / "packaging" / name, root / "packaging" / name)
            for arch in ("arm64", "amd64"):
                with tarfile.open(root / "dist/mos-nodecontrol-0.1.0-release.tar.gz", "w:gz") as archive:
                    deb = f"mos-nodecontrol_0.1.0_{arch}.deb"
                    for name in (deb, deb + ".md5", "functions"):
                        archive.addfile(tarfile.TarInfo("nodecontrol/0.1.0/" + name))
                for script, args, output in (("build-installer.py", [], "dist/install.sh"),
                                             ("windows/build.py", ["kit.zip"], "kit.zip")):
                    with self.subTest(arch=arch, script=script):
                        result = subprocess.run([sys.executable, "-I", "-B", "packaging/" + script, *args],
                                                cwd=root, capture_output=True, text=True, timeout=10)
                        if arch == "amd64":
                            self.assertEqual(result.returncode, 0, result.stderr)
                            self.assertTrue((root / output).is_file())
                        else:
                            self.assertNotEqual(result.returncode, 0)
                            self.assertIn("amd64", result.stderr)
                            self.assertFalse((root / output).exists())
            script = (root / "dist/install.sh").read_bytes()
            subprocess.run(["bash", "-n"], input=script, check=True, timeout=10)
            with zipfile.ZipFile(root / "kit.zip") as bundle:
                self.assertEqual(bundle.read("install-mos.sh"), script)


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
  -i) case "$2" in
        */packages/*) printf '%s\n' "$2" >> "$LAB/extra-installed" ;;
        *) cat "$2" > "$LAB/installed" ;;
      esac ;;
  --configure) echo configure >> "$LAB/extra-installed" ;;
  *) exit 2 ;;
esac""",
            "nodecontrol-ctl": """
version=$(cat "$LAB/installed") || exit 1
if [[ $version == "$FAIL_VERSION" ]]; then exit 1; fi
identity=node-one
if [[ $version == "$CHANGE_ID" ]]; then identity=node-other; fi
jq -n --arg v "$version" --arg id "$identity" '{plugin_version:$v,node_id:$id,public_key_fingerprint:$id}'""",
            "dpkg-query": """
if [[ ${EXTRAS_INSTALLED:-} == 1 ]]; then printf 'ii '; else exit 1; fi""",
            "sleep": ":",
            "apt-get.orig": """
printf '%s\n' "$*" >> "$LAB/apt-calls"
if [[ ${APT_FAIL:-} == 1 ]]; then exit 100; fi
for arg; do
  case "$arg" in Dir::Cache::archives=*) touch "${arg#*=}/zstd_1.0_amd64.deb" ;; esac
done""",
        }.items():
            tool = self.bin / name
            tool.write_text("#!/bin/bash\nset -eu\n" + body + "\n")
            tool.chmod(0o700)

    def install(self, version, build="", **options):
        deb = f"mos-nodecontrol_{version}_amd64.deb"
        content = version + build
        files = {"template.json": json.dumps({"version":version}), "settings.json": '{"logPool":""}',
                 f"{version}/{deb}": content,
                 f"{version}/{deb}.md5": hashlib.md5(content.encode()).hexdigest() + "  " + deb,
                 f"{version}/functions": "plugin_update() { return 0; }",
                 "packages/packages": "# extra tools\nzstd\nacl\n"}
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
               "FAIL_VERSION": "", "CHANGE_ID": "", "APT_FAIL": "", "EXTRAS_INSTALLED": "", **options}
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
        self.assertIn("A newer version of MOS NodeControl (0.2.0) is already on this server. Nothing was changed.", result.stdout)
        self.assertEqual((self.base / "installed").read_text(), "0.2.0")

    def test_a_different_build_of_the_same_version_is_refused(self):
        result = self.install("0.1.0")
        self.assertEqual(result.returncode, 0, result.stdout)
        staged = self.store / "0.1.0" / "mos-nodecontrol_0.1.0_amd64.deb"
        before = sorted(str(p.relative_to(self.store)) for p in self.store.rglob("*"))
        result = self.install("0.1.0", build="-other")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("This server already holds a different build of MOS NodeControl 0.1.0. Nothing was changed. "
                      "Install a release with a higher version number.", result.stdout)
        self.assertEqual(staged.read_text(), "0.1.0", "the staged package is the first build")
        self.assertEqual((self.base / "installed").read_text(), "0.1.0")
        self.assertEqual(sorted(str(p.relative_to(self.store)) for p in self.store.rglob("*")), before)
        # The same build again is accepted, as before.
        self.assertEqual(self.install("0.1.0").returncode, 0)


    def test_retry_requires_the_same_boot_files(self):
        result = self.install("0.1.0")
        self.assertEqual(result.returncode, 0, result.stdout)
        settings = self.store / "settings.json"
        settings.write_text('{"logPool":"my-pool"}')
        installed = self.base / "installed"
        installed.write_text("unchanged")
        for name in ("functions", "mos-nodecontrol_0.1.0_amd64.deb"):
            staged = self.store / "0.1.0" / name
            saved = self.base / name
            staged.rename(saved)
            for kind in ("missing", "changed", "symlink"):
                with self.subTest(name=name, kind=kind):
                    if kind == "changed":
                        staged.write_text("incomplete")
                    elif kind == "symlink":
                        staged.symlink_to(saved)
                    result = self.install("0.1.0")
                    self.assertNotEqual(result.returncode, 0, result.stdout)
                    self.assertIn("Nothing was changed", result.stdout)
                    self.assertEqual(installed.read_text(), "unchanged")
                    self.assertEqual(json.loads(settings.read_text())["logPool"], "my-pool")
                staged.unlink(missing_ok=True)
            saved.rename(staged)

    def test_mos_version_gate(self):
        accepted = ('{"version":"0.6.3","channel":"stable"}', '{"mos":{"version":"0.6.3","channel":"stable"}}',
                    '{"mos":{"version":"0.6.4","build":"20261205-0830","channel":"stable"},"base":[]}',
                    '{"version":"0.6.4","channel":"stable"}', '{"version":"0.6.4-stable"}')
        for release in accepted:
            with self.subTest(release=release):
                (self.base / "release").write_text(release)
                result = self.install("0.1.0")
                self.assertEqual(result.returncode, 0, result.stdout)
        for release in ('{"mos":{"version":"0.6.5","channel":"stable"}}', '{"mos":{"version":"0.6.4","channel":"beta"}}',
                        '{"version":"0.6.2","channel":"stable"}', '{}'):
            with self.subTest(release=release):
                (self.base / "release").write_text(release)
                result = self.install("0.2.0")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("supports MOS 0.6.3-stable and 0.6.4-stable", result.stdout)

    def test_older_version_folders_are_removed(self):
        # 0.9.9 then 0.9.10 and 0.9.12: versions compare as numbers, not text.
        for version in ("0.9.8", "0.9.9"):
            self.assertEqual(self.install(version).returncode, 0)
        # An update that ran before this clean-up existed left both behind.
        (self.store / "0.9.8").mkdir(exist_ok=True)
        (self.store / "0.9.8" / "mos-nodecontrol_0.9.8_amd64.deb").write_text("0.9.8")
        (self.store / "notes").mkdir()
        result = self.install("0.9.10")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("Removed the older staged version 0.9.8.", result.stdout)
        self.assertIn("Removed the older staged version 0.9.9.", result.stdout)
        result = self.install("0.9.12")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("Removed the older staged version 0.9.10.", result.stdout)
        self.assertEqual(sorted(p.name for p in self.store.iterdir()),
                         ["0.9.12", "notes", "packages", "settings.json", "template.json"])
        self.assertEqual((self.base / "installed").read_text(), "0.9.12")
        # A failed update keeps the version it falls back to.
        result = self.install("0.9.13", FAIL_VERSION="0.9.13")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Restored the previous installed package (0.9.12)", result.stdout)
        self.assertTrue((self.store / "0.9.12").is_dir())
        self.assertFalse((self.store / "0.9.13").exists())

    def test_extra_packages(self):
        result = self.install("0.1.0")
        self.assertEqual(result.returncode, 0, result.stdout)
        extras = self.store / "packages"
        self.assertEqual((extras / "packages").read_text(), "# extra tools\nzstd\nacl\n")
        self.assertEqual((extras / "packages").stat().st_mode & 0o777, 0o600, "the list keeps the mode MOS gives it")
        calls = (self.base / "apt-calls").read_text().splitlines()
        self.assertEqual(len(calls), 2)
        self.assertTrue(calls[0].endswith(" update"))
        self.assertIn("install -y --download-only --no-install-recommends", calls[1])
        self.assertIn(f"Dir::Cache::archives={extras}", calls[1])
        self.assertTrue(calls[1].endswith(" zstd acl"))
        self.assertEqual((self.base / "extra-installed").read_text().splitlines(),
                         [str(extras / "zstd_1.0_amd64.deb"), "configure"])
        self.assertEqual((self.base / "installed").read_text(), "0.1.0")
        self.assertIn("Extra packages installed: zstd acl", result.stdout)

    def test_extra_packages_already_there_ask_no_package_source(self):
        # Installed now, and each .deb kept for MOS's boot script: nothing is
        # fetched, so an update needs no network.
        extras = self.store / "packages"
        extras.mkdir(parents=True)
        for name in ("zstd_1.5_amd64.deb", "acl_2.3_amd64.deb"):
            (extras / name).write_text("kept")
        result = self.install("0.1.0", EXTRAS_INSTALLED="1")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertFalse((self.base / "apt-calls").exists(), "a package source was asked")
        self.assertFalse((self.base / "extra-installed").exists(), "an extra package was installed again")
        self.assertIn("Extra packages already installed: zstd acl", result.stdout)
        self.assertEqual((extras / "packages").read_text(), "# extra tools\nzstd\nacl\n")
        self.assertEqual((self.base / "installed").read_text(), "0.1.0")

    def test_extra_packages_are_fetched_when_a_copy_is_missing(self):
        # Installed now, but one .deb is not kept: the next boot without a
        # network could not install it, so it is fetched as before.
        extras = self.store / "packages"
        extras.mkdir(parents=True)
        (extras / "zstd_1.5_amd64.deb").write_text("kept")
        result = self.install("0.1.0", EXTRAS_INSTALLED="1")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual(len((self.base / "apt-calls").read_text().splitlines()), 2)
        self.assertIn("Extra packages installed: zstd acl", result.stdout)

    def test_extra_packages_failure_is_not_fatal(self):
        result = self.install("0.1.0", APT_FAIL="1")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("Warning: installing zstd acl failed", result.stdout)
        self.assertIn("is running and staged for boot", result.stdout)
        self.assertTrue((self.store / "packages" / "packages").is_file())
        self.assertEqual((self.base / "installed").read_text(), "0.1.0")


if __name__ == "__main__":
    unittest.main()
