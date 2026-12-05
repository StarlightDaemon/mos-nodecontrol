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

root = Path(__file__).resolve().parents[1]
version = (root / "VERSION").read_text().strip()
archive = (root / "dist" / f"mos-nodecontrol-{version}-release.tar.gz").read_bytes()
template = (root / "packaging" / "windows" / "install.sh.in").read_text()
script = (template.replace("@VERSION@", version)
          .replace("@ARCHIVE@", base64.encodebytes(archive).decode().strip())
          .replace("@SHA256@", hashlib.sha256(archive).hexdigest()))
out = root / "dist" / "install.sh"
out.write_text(script)
out.chmod(0o755)
print(f"wrote {out.relative_to(root)} ({len(script)} bytes) for {version}")
