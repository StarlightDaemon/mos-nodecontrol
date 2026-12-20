"""Why a start on the destination failed (OL-064): a fixed reason class, never the log text."""
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import stat
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import runtime_test as base  # noqa: E402  (the offline fixture of the move tests)

rt = base.rt
HOSTILE = "services: {web: {environment: {DB_PASSWORD: hunter2}}} <script>alert(1)</script> \x1b[31m"


def line(module, func, message, level="ERROR", name="guest"):
    return f"lxc-start {name} 20261208120000.123 {level:<8} {module} - ../src/lxc/{module}.c:{func}:42 - {message}\n"


class Classes(unittest.TestCase):
    def test_each_class(self):
        cases = {
            "gate": line("start", "lxc_init", 'Failed to run lxc.hook.pre-start for container "guest"'),
            "config": line("parse", "lxc_file_for_each_line_mmap", 'Failed to parse config file "x" at line "y"'),
            "network": line("network", "instantiate_macvlan", "No link for macvlan network device specified"),
            "rootfs": line("conf", "lxc_setup_rootfs_prepare_root", "Failed to setup rootfs"),
            "unknown": line("start", "__lxc_start", "Failed to spawn container \"guest\""),
        }
        for key, text in cases.items():
            self.assertEqual(rt.lxc_start_class(text.encode()), key, key)
        self.assertEqual(rt.lxc_start_class(b""), "unknown")
        self.assertEqual(rt.lxc_start_class(b"\xff\xfe\x00garbage"), "unknown")

    def test_earliest_cause_wins(self):
        log = (line("network", "lxc_setup_network", "Failed to setup netdev") +
               line("start", "lxc_init", 'Failed to run lxc.hook.pre-start for container "guest"') +
               line("conf", "x", "Failed to setup rootfs"))
        self.assertEqual(rt.lxc_start_class(log.encode()), "gate")

    def test_container_name_does_not_choose(self):
        # The name sits in every line; only the module and message are read.
        log = line("start", "__lxc_start", "Failed to spawn", name="network") + line("start", "x", "y", name="rootfs")
        self.assertEqual(rt.lxc_start_class(log.encode()), "unknown")
        self.assertEqual(rt.lxc_start_class(line("start", "__lxc_start", "Failed", name="").replace("  ", " ").encode()), "unknown")

    def test_lower_levels_ignored(self):
        self.assertEqual(rt.lxc_start_class(line("network", "x", "No link for", level="WARN").encode()), "unknown")

    def test_only_the_first_part_is_read(self):
        padding = ("x" * 200 + "\n") * (rt.START_LOG_LIMIT // 201 + 1)
        log = padding + line("network", "x", "Failed to setup netdev")
        self.assertEqual(rt.lxc_start_class(log.encode()), "unknown")

    def test_compose_classes(self):
        self.assertEqual(rt.compose_start_class([]), "missing")
        self.assertEqual(rt.compose_start_class([{"Status": "exited", "ExitCode": 1, "OOMKilled": True}]), "oom")
        self.assertEqual(rt.compose_start_class([{"Status": "running", "Health": {"Status": "unhealthy"}}]), "unhealthy")
        self.assertEqual(rt.compose_start_class([{"Status": "running"}, {"Status": "exited", "Error": HOSTILE}]), "exited")
        self.assertEqual(rt.compose_start_class([{"Status": "running"}]), "unknown")
        self.assertEqual(rt.compose_start_class([None]), "unknown")

    def test_a_published_port_that_is_taken(self):
        docker = ("failed to set up container networking: driver failed programming external connectivity on endpoint "
                  "compose_guest-web-1 (0123abcd): Bind for 127.0.0.1:18099 failed: port is already allocated")
        kernel = "failed to bind host port for 0.0.0.0:8080:10.0.0.7:80/tcp: address already in use\n"
        for text in (docker, kernel):
            self.assertEqual(rt.compose_start_class([{"Status": "running"}, {"Status": "created", "ExitCode": 128, "Error": text}]), "port")
        # Only the end of the text counts: a command or name inside it cannot choose the class.
        named = 'exec: "port is already allocated": executable file not found in $PATH'
        self.assertEqual(rt.compose_start_class([{"Status": "created", "Error": named}]), "unknown")
        # Only for a container that never started: one that ran and stopped is "exited".
        self.assertEqual(rt.compose_start_class([{"Status": "exited", "ExitCode": 1, "Error": docker}]), "exited")
        self.assertEqual(rt.compose_start_class([{"Status": "created", "Error": None}]), "unknown")
        self.assertEqual(rt.compose_start_class([{"Status": "created", "Error": ["port is already allocated"]}]), "unknown")
        # An error that is not text is passed over; it does not hide another container's class.
        self.assertEqual(rt.compose_start_class([{"Status": "created", "Error": None}, {"Status": "exited", "ExitCode": 1}]), "exited")

    def test_a_failed_command_names_its_fixed_words_only(self):
        compose = ["docker", "compose", "--project-directory", "/mnt/pool/apps/secret-name", "-p", "secret-name",
                   "-f", "/mnt/pool/apps/secret-name/compose.yaml", "down", "--remove-orphans"]
        self.assertEqual(rt.operation(compose), "docker compose down")
        self.assertEqual(rt.operation(["docker", "volume", "inspect", "secret-name_data"]), "docker volume inspect")
        self.assertEqual(rt.operation(["docker", "ps", "-aq", "--filter", "volume=secret-name_data"]), "docker ps")
        self.assertEqual(rt.operation(["lxc-start", "-n", "secret-name"]), "lxc-start")
        self.assertEqual(rt.operation(["docker-compose", "-p", "secret-name", "up", "-d"]), "docker-compose up")
        with self.assertRaises(rt.Refusal) as refused:
            rt.run(["false", "secret-name"])
        self.assertEqual(str(refused.exception), "false operation failed with status 1")

    def test_every_class_has_words(self):
        keys = {k for k, _ in rt.LXC_CLASSES} | {"exited", "unhealthy", "oom", "missing", "port", "unknown"}
        self.assertEqual(keys, set(rt.START_WORDS))


class Activation(base.Moves):
    """A destination whose lxc-start fails: the refusal names the class and the log, nothing else."""

    # The fixture's own move tests run in runtime_test.py, not again here.
    test_lxc = test_compose = test_lxc_activation_receipt_retry = test_compose_activation_receipt_retry = None
    test_archive_workers = test_hostile_namespace = None

    def fake_tool(self, log_text, status):
        tools = self.base / "tools"
        tools.mkdir(exist_ok=True)
        data = tools / "log.txt"
        data.write_text(log_text)
        script = tools / "lxc-start"
        # Like lxc-start -o FILE -l ERROR: append LXC's lines to FILE and fail.
        script.write_text("#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -o ] && out=$2; shift; done\n"
                          f"cat '{data}' >> \"$out\"\nexit {status}\n")
        script.chmod(0o700)
        return script

    def run_to_activation(self, kind, tool_command):
        with base.fixture_root(self.base), patch.object(rt, "run", self.command):
            a = self.setup_node("source", kind, True)
            b = self.setup_node("destination", kind, False)
            self.current = a.pool
            a.adopt()
            a.quarantine()
            a.export()
            backup = a.file("archive")
            self.grant["sha256"] = hashlib.sha256(backup.read_bytes()).hexdigest()
            self.current = b.pool
            shutil.copyfile(backup, b.file("incoming"))
            with b.file("incoming").open("rb") as verified:
                b.archive_fd = verified.fileno()
                b.prepare()
            with patch.object(rt, "run", tool_command):
                with self.assertRaises(rt.Refusal) as caught:
                    b.activate()
            return b, str(caught.exception)

    def lxc_failure(self, log_text, expected):
        script = self.fake_tool(log_text, 1)
        seen = {}

        def command(args, **kw):
            if args[0] == "lxc-start":
                seen["args"] = args
                return base.execute([str(script), *args[1:]], **kw)
            return self.command(args, **kw)

        b, message = self.run_to_activation("lxc", command)
        logs = b.state / "startlogs"
        log = logs / (self.workload + ".log")
        self.assertEqual(seen["args"][-4:], ["-o", str(log), "-l", "ERROR"])
        self.assertIn(f"(reason: {expected})", message)
        self.assertIn(rt.START_WORDS[expected], message)
        self.assertIn(str(log), message)
        for word in ("hunter2", "script", "\x1b", "macvlan", "pre-start", "Failed"):
            self.assertNotIn(word, message)
        self.assertEqual((logs / (self.workload + ".start")).read_text(), expected)
        self.assertEqual(stat.S_IMODE(logs.stat().st_mode), 0o700)
        self.assertFalse(b.file("activated").exists())
        return b, script, command

    def test_gate_refusal(self):
        self.lxc_failure(HOSTILE + "\n" + line("start", "lxc_init", 'Failed to run lxc.hook.pre-start for container "guest"'), "gate")

    def test_network(self):
        self.lxc_failure(line("network", "instantiate_macvlan", "No link for macvlan network device specified " + HOSTILE), "network")

    def test_hostile_log_only(self):
        self.lxc_failure(HOSTILE * 50, "unknown")

    def test_log_replaced_and_class_cleared_after_a_good_start(self):
        b, script, _ = self.lxc_failure(line("conf", "x", "Failed to setup rootfs"), "rootfs")
        log = b.state / "startlogs" / (self.workload + ".log")
        size = log.stat().st_size
        script.write_text("#!/bin/sh\nexit 0\n")

        def command(args, **kw):
            if args[0] == "lxc-start":
                base.execute([str(script), *args[1:]], **kw)
                self.running[str(b.pool)] = True
                return None
            return self.command(args, **kw)

        with base.fixture_root(self.base), patch.object(rt, "run", command):
            self.current = b.pool
            b.activate()
        self.assertGreater(size, 0)
        self.assertFalse(log.exists(), "the log of the failed attempt is replaced on the next one")
        self.assertFalse((b.state / "startlogs" / (self.workload + ".start")).exists())
        self.assertTrue(b.file("activated").exists())

    def test_compose_folder_change_stops_diagnostics(self):
        moved = False

        def command(args, **kw):
            nonlocal moved
            self.assertFalse(moved, "no more commands after the folder changed")
            if args[0] in ("docker", "docker-compose") and "up" in args:
                folder = self.current / "appdata" / "compose_guest"
                folder.rename(folder.with_name("moved"))
                moved = True
                return ""
            return self.command(args, **kw)

        b, message = self.run_to_activation("compose", command)
        self.assertTrue(moved)
        self.assertEqual(message, rt.CHANGED)
        self.assertFalse((b.state / "startlogs" / (self.workload + ".start")).exists())
        self.assertFalse(b.file("activated").exists())

    def test_compose_failure(self):
        def command(args, **kw):
            if args[0] in ("docker", "docker-compose") and "up" in args:
                raise rt.Refusal("docker-compose operation failed with status 1")
            if args[:3] == ["docker", "ps", "-aq"] and args[-1].startswith("label=com.docker.compose.project="):
                return "c1\nc2"
            if args[:2] == ["docker", "inspect"]:
                return json.dumps({"Status": "exited", "ExitCode": 3, "Error": HOSTILE})
            return self.command(args, **kw)

        b, message = self.run_to_activation("compose", command)
        self.assertIn("(reason: exited)", message)
        self.assertIn("docker compose -p compose_guest ps -a", message)
        self.assertNotIn("hunter2", message)
        self.assertEqual((b.state / "startlogs" / (self.workload + ".start")).read_text(), "exited")

    def test_compose_failure_on_a_taken_port(self):
        def command(args, **kw):
            if args[0] in ("docker", "docker-compose") and "up" in args:
                raise rt.Refusal("docker-compose operation failed with status 1")
            if args[:3] == ["docker", "ps", "-aq"] and args[-1].startswith("label=com.docker.compose.project="):
                return "c1"
            if args[:2] == ["docker", "inspect"]:
                return json.dumps({"Status": "created", "ExitCode": 128, "Error": "Bind for 10.0.0.5:8080 failed: port is already allocated"})
            return self.command(args, **kw)

        b, message = self.run_to_activation("compose", command)
        self.assertIn("a port it publishes is already in use on this server (reason: port)", message)
        self.assertNotIn("10.0.0.5", message)
        self.assertNotIn("Bind for", message)
        self.assertEqual((b.state / "startlogs" / (self.workload + ".start")).read_text(), "port")


if __name__ == "__main__":
    unittest.main()
