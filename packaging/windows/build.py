"""Build the private Windows installer with an embedded, checksum-verified MOS archive."""
from pathlib import Path
import runpy
import sys
import zipfile

here = Path(__file__).resolve().parent
builder = runpy.run_path(str(here.parent / "build-installer.py"))
script = builder["render_installer"]()
output = Path(sys.argv[1])
with zipfile.ZipFile(output, "w") as bundle:
    for name, content in (("Install.cmd", (here / "Install.cmd").read_text().replace("\n", "\r\n")),
                          ("install-mos.sh", script), ("START HERE.txt",
                              "Extract all files. Double-click Install.cmd. Enter the MOS hostname or IPv4 address.\r\n"
                              "Windows uses OpenSSH to sign in as root on the guest and install the plugin.\r\n"
                              "Open Plugins > MOS NodeControl over HTTPS. On a fresh node choose storage first.\r\n"
                              "Connect MOS session, then Add node. Approve the connection in the second MOS window.\r\n")):
        entry = zipfile.ZipInfo(name, (2026, 1, 1, 0, 0, 0))
        entry.compress_type = zipfile.ZIP_DEFLATED
        bundle.writestr(entry, content)
