"""The runtime helper's archive refusals, each fed the one input it exists to refuse.

A received archive is checked member by member before anything is unpacked,
and a Compose bundle is checked again once unpacked. Every case checks the
refusal and that nothing was written outside the unpack folder: a folder
beside it, which a hostile archive would aim at, stays as it was.
"""
import hashlib
import io
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import fences_test  # noqa: E402  (the fence fixture, for the Compose bundle cases)
import runtime_test as base  # noqa: E402  (the offline fixture of the move tests)

rt = base.rt
LIMIT = 1 << 20


def entry(name, kind=tarfile.REGTYPE, data=b"", link="", pax=None):
    info = tarfile.TarInfo(name)
    info.type = kind
    info.linkname = link
    info.mode = 0o700 if kind == tarfile.DIRTYPE else 0o600
    if pax:
        info.pax_headers = pax
    if kind == tarfile.REGTYPE:
        info.size = len(data)
    return info, data


def root():
    return entry(".", tarfile.DIRTYPE)


def tar_bytes(members):
    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode="w", format=tarfile.PAX_FORMAT) as t:
        for info, data in members:
            t.addfile(info, io.BytesIO(data) if info.isreg() else None)
    return out.getvalue()


def snapshot(folder):
    """Every path below folder with its type and content, to compare before and after."""
    seen = {}
    for dirpath, dirnames, filenames in os.walk(folder):
        for name in dirnames + filenames:
            p = Path(dirpath) / name
            seen[str(p.relative_to(folder))] = (p.is_symlink(), p.read_bytes() if p.is_file() and not p.is_symlink() else None)
    return seen


class Members(unittest.TestCase):
    """validate_archive, then unpack, for one archive at a time."""

    def setUp(self):
        self.tmp = Path(self.enterContext(tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"])))
        self.output = self.tmp / "out"
        self.output.mkdir(mode=0o700)
        self.outside = self.tmp / "outside"
        self.outside.mkdir()
        (self.outside / "kept").write_bytes(b"outside the workload")
        self.before = snapshot(self.outside)

    def archive(self, members):
        raw = self.tmp / "in.tar"
        raw.write_bytes(tar_bytes(members))
        subprocess.run(["zstd", "-q", "--rm", str(raw)], check=True)
        path = self.tmp / "in.tar.zst"
        path.chmod(0o600)
        return path

    def refused(self, members, limit=LIMIT):
        with self.assertRaises(rt.Refusal):
            rt.validate_archive(io.BytesIO(tar_bytes(members)), limit)
        with self.assertRaises(rt.Refusal):
            rt.unpack(self.archive(members), self.output, limit)
        self.assertEqual(list(self.output.iterdir()), [], "something was unpacked")
        self.assertEqual(snapshot(self.outside), self.before, "the folder beside the unpack folder changed")

    def test_control_archive_is_unpacked(self):
        members = [root(), entry("dir", tarfile.DIRTYPE), entry("dir/f", data=b"workload"),
                   entry("sym", tarfile.SYMTYPE, link="dir/f"), entry("hard", tarfile.LNKTYPE, link="dir/f")]
        rt.validate_archive(io.BytesIO(tar_bytes(members)), LIMIT)
        rt.unpack(self.archive(members), self.output, LIMIT)
        self.assertEqual((self.output / "dir" / "f").read_bytes(), b"workload")
        self.assertTrue((self.output / "hard").samefile(self.output / "dir" / "f"))
        self.assertEqual(snapshot(self.outside), self.before)

    def test_expanded_size_at_the_limit_is_accepted(self):
        rt.validate_archive(io.BytesIO(tar_bytes([root(), entry("f", data=b"x" * 64)])), 64)

    # Member names.

    def test_absolute_name(self):
        # An absolute name would be written wherever it points.
        self.refused([root(), entry(str(self.outside / "planted"), data=b"x")])

    def test_parent_reference(self):
        # ".." climbs out of the unpack folder.
        self.refused([root(), entry("../outside/planted", data=b"x")])

    def test_parent_reference_named_as_a_folder(self):
        # The same, with ".." itself given as a folder member first.
        self.refused([root(), entry("..", tarfile.DIRTYPE), entry("../planted", data=b"x")])

    def test_duplicate_name(self):
        # A second member of the same name replaces the first after it was checked.
        self.refused([root(), entry("f", data=b"a"), entry("f", data=b"b")])

    def test_parent_not_in_the_archive(self):
        # A parent the archive does not create was not checked to be a folder.
        self.refused([root(), entry("missing/f", data=b"x")])

    def test_parent_is_a_file(self):
        self.refused([root(), entry("a", data=b"x"), entry("a/f", data=b"x")])

    def test_parent_is_a_symbolic_link(self):
        # Writing below a link writes where the link points.
        self.refused([root(), entry("a", tarfile.SYMTYPE, link=str(self.outside)), entry("a/planted", data=b"x")])

    # Member types.

    def test_character_device(self):
        # A device node in the workload's data opens the host's device.
        self.refused([root(), entry("dev", tarfile.CHRTYPE)])

    def test_block_device(self):
        self.refused([root(), entry("dev", tarfile.BLKTYPE)])

    def test_fifo(self):
        self.refused([root(), entry("pipe", tarfile.FIFOTYPE)])

    # Hard links.

    def test_hard_link_outside(self):
        # A hard link to a file outside the archive makes that file part of the workload.
        self.refused([root(), entry("h", tarfile.LNKTYPE, link=str(self.outside / "kept"))])

    def test_hard_link_up(self):
        self.refused([root(), entry("h", tarfile.LNKTYPE, link="../outside/kept")])

    def test_hard_link_to_a_later_member(self):
        # The target was not yet checked when the link is made.
        self.refused([root(), entry("h", tarfile.LNKTYPE, link="f"), entry("f", data=b"x")])

    def test_hard_link_to_a_symbolic_link(self):
        self.refused([root(), entry("s", tarfile.SYMTYPE, link=str(self.outside / "kept")), entry("h", tarfile.LNKTYPE, link="s")])

    def test_hard_link_to_a_folder(self):
        self.refused([root(), entry("d", tarfile.DIRTYPE), entry("h", tarfile.LNKTYPE, link="d")])

    # Metadata and root.

    def test_multi_volume_header(self):
        # A continued member is not the whole file that was checked.
        self.refused([root(), entry("f", data=b"x", pax={"GNU.volume.label": "v"})])

    def test_file_flags_header(self):
        # File flags such as immutable outlive the move and block clean-up.
        self.refused([root(), entry("f", data=b"x", pax={"SCHILY.fflags": "schg"})])

    def test_missing_root(self):
        self.refused([entry("f", data=b"x")])

    def test_root_is_a_symbolic_link(self):
        # The unpack folder itself would be replaced by a link.
        self.refused([entry(".", tarfile.SYMTYPE, link=str(self.outside))])

    # Budgets.

    def test_expanded_size_over_the_limit(self):
        # The destination approved this much space for the workload.
        self.refused([root(), entry("f", data=b"x" * 65)], limit=64)

    def test_expanded_size_over_the_limit_is_named(self):
        with self.assertRaisesRegex(rt.Refusal, "destination limit"):
            rt.unpack(self.archive([root(), entry("f", data=b"x" * 65)]), self.output, 64)
        self.assertEqual(list(self.output.iterdir()), [])

    def test_decompressed_stream_over_the_budget(self):
        # Padding after the end of the archive still costs the decompressor's work.
        class Padded(io.RawIOBase):
            def __init__(self, head, total):
                self.head, self.total, self.at = head, total, 0

            def readable(self):
                return True

            def readinto(self, b):
                n = min(len(b), self.total - self.at)
                part = self.head[self.at:self.at + n]
                b[:n] = part + bytes(n - len(part))
                self.at += n
                return n

        head = tar_bytes([root()])
        budget = 256 * 1024 * 1024
        stream = io.BufferedReader(Padded(head, budget + 64 * 1024), buffer_size=1 << 16)
        with self.assertRaises(rt.ArchiveBudget):
            rt.validate_archive(stream, 0)

    def test_validator_as_administrator(self):
        # The parser runs only without root, so a parser fault cannot write anywhere.
        with patch.object(rt.os, "geteuid", lambda: 0), self.assertRaises(rt.Refusal):
            rt.validate_archive(io.BytesIO(tar_bytes([root()])), LIMIT)

    # The archive file itself.

    def test_archive_writable_by_others(self):
        # Another account could change the archive between the check and the unpack.
        path = self.archive([root(), entry("f", data=b"x")])
        path.chmod(0o620)
        with self.assertRaises(rt.Refusal):
            rt.unpack(path, self.output, LIMIT)
        self.assertEqual(list(self.output.iterdir()), [])

    def test_archive_not_a_regular_file(self):
        pipe = self.tmp / "pipe"
        os.mkfifo(pipe, 0o600)
        with self.assertRaises(rt.Refusal):
            rt.unpack(pipe, self.output, LIMIT)
        self.assertEqual(list(self.output.iterdir()), [])

    def test_data_after_the_compressed_archive(self):
        # Bytes after the archive mean the decompressor did not read what was checked.
        path = self.archive([root(), entry("f", data=b"x")])
        with path.open("ab") as f:
            f.write(b"sample trailing bytes")
        with self.assertRaises(rt.Refusal):
            rt.unpack(path, self.output, LIMIT)
        self.assertEqual(snapshot(self.outside), self.before)

    def test_unpack_that_fails_is_refused(self):
        # A half-written unpack is not the workload's data.
        path = self.archive([root(), entry("f", data=b"x")])
        self.output.chmod(0o500)
        self.addCleanup(self.output.chmod, 0o700)
        with self.assertRaises(rt.Refusal):
            rt.unpack(path, self.output, LIMIT)
        self.assertEqual(list(self.output.iterdir()), [])
        self.assertEqual(snapshot(self.outside), self.before)

    def test_archive_path_is_a_symbolic_link(self):
        # Only the staged file is unpacked, never what a link at its name points to.
        path = self.archive([root(), entry("f", data=b"x")])
        link = self.tmp / "link.tar.zst"
        link.symlink_to(path)
        with self.assertRaises(OSError):
            rt.unpack(link, self.output, LIMIT)
        self.assertEqual(list(self.output.iterdir()), [])

    def test_damaged_compression(self):
        # A truncated archive is not the archive whose digest was checked.
        path = self.archive([root(), entry("f", data=os.urandom(4096))])
        data = path.read_bytes()
        path.write_bytes(data[:len(data) - 8])
        with self.assertRaises(rt.Refusal):
            rt.unpack(path, self.output, LIMIT)
        self.assertEqual(snapshot(self.outside), self.before)


class Bundles(fences_test.Fences):
    """A Compose bundle that unpacks but is not the bundle preparation expects."""

    def bundle(self, kind, change):
        """The fixture's hand-over, with the archive replaced by a plain bundle that change alters."""
        a, b = self.handed_over(kind)
        members = [root(), entry("bind", tarfile.DIRTYPE), entry("bind/value", data=b"workload fixture"),
                   entry("volumes", tarfile.DIRTYPE), entry("volumes/db", tarfile.DIRTYPE),
                   entry("volumes/db/sql", data=b"volume fixture")]
        raw = b.stage / "crafted.tar"
        raw.write_bytes(tar_bytes(change(members)))
        incoming = b.file("incoming")
        subprocess.run(["zstd", "-q", "--rm", "-f", str(raw), "-o", str(incoming)], check=True)
        incoming.chmod(0o600)
        self.grant["sha256"] = hashlib.sha256(incoming.read_bytes()).hexdigest()
        return a, b

    def refused_bundle(self, change, message):
        outside = self.base / "outside"
        outside.mkdir()
        (outside / "kept").write_bytes(b"outside the workload")
        before = snapshot(outside)
        a, b = self.bundle("compose", change)
        with self.assertRaisesRegex(rt.Refusal, message):
            b.prepare()
        self.assertFalse(b.file("prepared").exists())
        self.assertFalse(self.running[str(b.pool)])
        self.assertFalse(os.path.lexists(b.data_io))
        self.assertEqual(snapshot(outside), before)

    def test_control_bundle_is_prepared(self):
        a, b = self.bundle("compose", lambda members: members)
        b.prepare()
        self.assertTrue(b.file("prepared").exists())

    def test_extra_top_level_entry(self):
        # Only the bind folder and the named volumes are carried; anything else is not this workload's.
        self.refused_bundle(lambda ms: ms + [entry("other", tarfile.DIRTYPE)], "invalid Compose bundle")

    def test_bind_folder_is_a_link(self):
        # A link would make the workload's data folder point anywhere.
        def change(ms):
            ms = [m for m in ms if m[0].name != "bind" and not m[0].name.startswith("bind/")]
            return ms + [entry("bind", tarfile.SYMTYPE, link=str(self.base / "outside"))]
        self.refused_bundle(change, "volume mapping differs")

    def test_volume_is_a_link(self):
        def change(ms):
            ms = [m for m in ms if not m[0].name.startswith("volumes/db")]
            return ms + [entry("volumes/db", tarfile.SYMTYPE, link=str(self.base / "outside"))]
        self.refused_bundle(change, "volume mapping differs|invalid volume member")

    def test_unexpected_volume(self):
        # A volume the definition does not name would be created and filled at the destination.
        self.refused_bundle(lambda ms: ms + [entry("volumes/other", tarfile.DIRTYPE)], "volume mapping differs")

    def test_missing_volume(self):
        self.refused_bundle(lambda ms: [m for m in ms if not m[0].name.startswith("volumes/db")],
                            "volume mapping differs")

    def test_destination_data_exists(self):
        # Data already at the destination's path would be replaced by the move.
        for kind in ("lxc", "compose"):
            with self.subTest(kind=kind):
                b = self.setup_node("destination-" + kind, kind, False)
                self.current = b.pool
                b.data_io.mkdir()
                (b.data_io / "kept").write_bytes(b"destination data")
                with self.assertRaisesRegex(rt.Refusal, "destination workload path exists"):
                    b.target_check()
                self.assertEqual((b.data_io / "kept").read_bytes(), b"destination data")

    def test_destination_container_definition_exists(self):
        # A container already defined at the destination would be replaced by the move.
        b = self.setup_node("destination", "lxc", False)
        self.current = b.pool
        b.definition_io.write_text("lxc.uts.name = sample\n")
        with self.assertRaisesRegex(rt.Refusal, "destination workload path exists"):
            b.target_check()
        self.assertEqual(b.definition_io.read_text(), "lxc.uts.name = sample\n")

    def test_prepared_receipt_for_another_archive(self):
        # Data prepared from another archive must not pass as this one's.
        a, b = self.prepared("compose")
        self.grant["sha256"] = fences_test.OTHER
        with self.assertRaisesRegex(rt.Refusal, "prepared digest mismatch"):
            b.prepare()
        self.assertFalse(os.path.lexists(b.data_io))
        self.assertFalse(self.running[str(b.pool)])


class Export(fences_test.Fences):
    """The source packs only its own fenced data: each case refuses one wrong volume state."""

    def fenced(self):
        a = self.source("compose")
        self.current = a.pool
        a.quarantine()
        self.volume = self.volume_names[str(a.pool)]["compose_guest_db"]
        return a

    def untouched_volume(self, a):
        self.assertEqual((self.volume / "sql").read_bytes(), b"volume fixture", "the volume's data moved")
        self.assertFalse(a.file("archive").exists(), "an archive was written")

    def test_volume_still_attached(self):
        # A container still using the volume would keep changing it after it was packed.
        a = self.fenced()
        command = self.command

        def attached(args, **kw):
            if args[:3] == ["docker", "ps", "-aq"] and "volume=compose_guest_db" in args:
                return "0123456789ab"
            return command(args, **kw)

        with patch.object(rt, "run", attached), self.assertRaisesRegex(rt.Refusal, "still attached"):
            a.export()
        self.untouched_volume(a)

    def test_quarantine_slot_holds_data(self):
        # The slot is exchanged with the volume; data in it would land in the volume's place.
        a = self.fenced()
        slot = a.file("volume-db")
        slot.mkdir(mode=0o700)
        (slot / "other").write_bytes(b"not this volume")
        with self.assertRaisesRegex(rt.Refusal, "slot contains data"):
            a.export()
        self.untouched_volume(a)
        self.assertEqual((slot / "other").read_bytes(), b"not this volume")

    def test_volume_replaced_since_the_receipt(self):
        # Only the volume folder recorded at the first attempt may be packed.
        a = self.fenced()
        rt.write(a.file("original-db"), str(self.volume.stat().st_ino + 1).encode())
        with self.assertRaisesRegex(rt.Refusal, "volume identity changed"):
            a.export()
        self.assertFalse(a.file("archive").exists(), "an archive was written")


for _class in (Bundles, Export):
    for _name in dir(fences_test.Fences):
        if _name.startswith("test_") and _name not in _class.__dict__:
            setattr(_class, _name, None)


if __name__ == "__main__":
    unittest.main()
