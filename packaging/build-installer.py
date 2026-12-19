"""Write dist/install.sh: a one-command installer with the release archive embedded.

Run after `make package`. The release workflow uploads the result as a release
asset, so a MOS root terminal can install the latest release with:

  curl -fsSL https://github.com/StarlightDaemon/mos-nodecontrol/releases/latest/download/install.sh -o /tmp/nc-install.sh && bash /tmp/nc-install.sh

The script body is packaging/windows/install.sh.in (also used by the private
Windows kit). It verifies its embedded archive before changing anything.
"""
from pathlib import Path
import base64
import hashlib
import io
import tarfile

root = Path(__file__).resolve().parents[1]


def render_installer():
    version = (root / "VERSION").read_text().strip()
    archive = (root / "dist" / f"mos-nodecontrol-{version}-release.tar.gz").read_bytes()
    # Both installer entry points run the same amd64-only shell script.
    # The archive filename alone does not distinguish an arm64 build.
    deb = f"nodecontrol/{version}/mos-nodecontrol_{version}_amd64.deb"
    required = {deb, deb + ".md5", f"nodecontrol/{version}/functions"}
    with tarfile.open(fileobj=io.BytesIO(archive), mode="r:gz") as payload:
        files = {member.name for member in payload if member.isfile()}
    if not required.issubset(files):
        raise SystemExit(f"Expected the amd64 package, checksum and boot hooks for {version}. Run make package ARCH=amd64.")
    template = (root / "packaging" / "windows" / "install.sh.in").read_text()
    return (template.replace("@VERSION@", version)
            .replace("@ARCHIVE@", base64.encodebytes(archive).decode().strip())
            .replace("@SHA256@", hashlib.sha256(archive).hexdigest()))


if __name__ == "__main__":
    script = render_installer()
    out = root / "dist" / "install.sh"
    out.write_text(script)
    out.chmod(0o755)
    print(f"wrote {out.relative_to(root)} ({len(script)} bytes)")
