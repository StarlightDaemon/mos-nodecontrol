"""The runtime helper's fence, quarantine and start refusals, each fed the one input it exists to refuse.

Every case checks the refusal and that nothing went further: the source keeps
running and keeps its data, or the destination starts nothing. These are the
checks behind "a workload never runs on two servers at once".
"""
import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import runtime_test as base  # noqa: E402  (the offline fixture of the move tests)

rt = base.rt
OTHER = "c" * 64


class Fences(base.Moves):
    test_lxc = test_compose = test_lxc_activation_receipt_retry = test_compose_activation_receipt_retry = None
    test_archive_workers = test_hostile_namespace = test_gate_script_matches_the_agent = None
    test_old_start_check_is_rewritten_and_a_foreign_one_refused = test_lxc_start_check_is_never_written_under_boot = None
    test_lxc_snapshots_go_with_the_retained_data = test_lxc_snapshots_after_a_move_away_and_back = None
    test_lxc_snaps_link_is_refused_before_anything_stops = None
    test_lxc_snapshots_stay_when_the_move_is_refused_before_the_fence = None
    test_compose_archive_limit_is_set_after_the_docker_commands = None
    test_lxc_archive_limit_is_set_just_before_unpacking = None
    test_preparation_starts_without_the_archive_limit = test_the_archive_limit_is_one_gibibyte_and_inherited = None

    def setUp(self):
        super().setUp()
        self.stack = base.fixture_root(self.base)
        self.stack.enter_context(patch.object(rt, "run", lambda args, **kw: self.command(args, **kw)))
        self.addCleanup(self.stack.close)

    def source(self, kind):
        a = self.setup_node("source", kind, True)
        self.current = a.pool
        a.adopt()
        return a

    def untouched_source(self, a):
        """The fence did not go ahead: the source still runs and holds its data."""
        self.assertTrue(self.running[str(a.pool)], "the source was stopped")
        self.assertTrue(os.path.isdir(a.data_io), "the source data was moved away")
        self.assertFalse(a.file("data").exists())
        if a.lxc:
            self.assertTrue(a.definition.exists(), "the source definition was moved away")
        else:
            self.assertTrue(a.permit.exists(), "the source permission was moved away")

    def handed_over(self, kind):
        """A source fenced and exported, and a destination prepared from its archive."""
        a = self.source(kind)
        b = self.setup_node("destination", kind, False)
        self.current = a.pool
        a.quarantine()
        a.export()
        self.grant["sha256"] = hashlib.sha256(a.file("archive").read_bytes()).hexdigest()
        self.current = b.pool
        shutil.copyfile(a.file("archive"), b.file("incoming"))
        return a, b

    def prepared(self, kind):
        a, b = self.handed_over(kind)
        b.prepare()
        self.assertFalse(self.running[str(b.pool)])
        return a, b

    def model(self, a):
        return self.models[str(a.pool)]["services"]["web"]["volumes"]

    def permit_mount(self, a):
        return next(v for v in self.model(a) if v["source"] == str(a.permit))

    # Compose definitions (compose_check).

    def test_permission_mount_must_be_read_only(self):
        # A writable permission lets the workload keep or forge its own right to run.
        a = self.source("compose")
        self.permit_mount(a).pop("read_only")
        with self.assertRaisesRegex(rt.Refusal, "permission mount must be read-only"):
            a.quarantine()
        self.untouched_source(a)
        self.permit_mount(a)["read_only"] = False
        with self.assertRaisesRegex(rt.Refusal, "permission mount must be read-only"):
            a.quarantine()
        self.untouched_source(a)

    def test_permission_mount_must_not_create_its_host_path(self):
        # Docker would create a missing permission as an empty folder and start anyway.
        a = self.source("compose")
        self.permit_mount(a)["bind"]["create_host_path"] = True
        with self.assertRaisesRegex(rt.Refusal, "permission mount must be read-only with create_host_path false"):
            a.quarantine()
        self.untouched_source(a)

    def test_permission_mount_must_reach_the_fixed_target(self):
        a = self.source("compose")
        self.permit_mount(a)["target"] = "/elsewhere"
        with self.assertRaisesRegex(rt.Refusal, "permission mount must be read-only"):
            a.quarantine()
        self.untouched_source(a)

    def test_every_service_needs_the_permission_mount(self):
        # A service without it would start on any server, permission or not.
        a = self.source("compose")
        data_mount = next(v for v in self.model(a) if v["type"] == "bind" and v["source"] == str(a.data))
        self.models[str(a.pool)]["services"]["side"] = {"image": "fixture", "volumes": [dict(data_mount)]}
        with self.assertRaisesRegex(rt.Refusal, "every Compose service needs the persistent permission mount"):
            a.quarantine()
        self.untouched_source(a)
        # The same at the destination, before anything is prepared.
        b = self.setup_node("destination", "compose", False)
        self.current = b.pool
        self.model(b).remove(self.permit_mount(b))
        with self.assertRaisesRegex(rt.Refusal, "every Compose service needs the persistent permission mount"):
            b.target_check()

    def run_with_containers(self, a, containers):
        """Source check with the Docker double reporting these containers; the first is the project's."""
        everything = {c["Id"]: c for c in containers}
        command = self.command

        def listing(args, **kw):
            if args[:3] == ["docker", "ps", "-aq"]:
                if args[-1] == "label=com.docker.compose.project=" + a.project:
                    return containers[0]["Id"]
                if args[-1] == "--no-trunc":
                    return "\n".join(everything)
            if args[:2] == ["docker", "inspect"] and args[-1] in everything:
                return json.dumps([everything[args[-1]]])
            return command(args, **kw)

        self.command = listing
        try:
            a.quarantine()
        finally:
            self.command = command

    def container(self, cid, name, *mounts):
        return {"Id": cid, "Name": "/" + name, "HostConfig": {"NetworkMode": "bridge"},
                "Mounts": [{"Type": "bind", "Source": str(m)} for m in mounts]}

    def test_project_container_with_an_unlisted_mount_is_refused(self):
        # A running container's real mounts must be the ones the definition lists,
        # or data the move does not carry stays behind and keeps changing.
        a = self.source("compose")
        stray = a.pool / "stray"
        stray.mkdir()
        with self.assertRaisesRegex(rt.Refusal, "runtime has an unenumerated volume"):
            self.run_with_containers(a, [self.container("cid-web", "compose_guest-web-1", a.data, a.permit, stray)])
        self.untouched_source(a)

    def test_other_container_sharing_the_data_is_refused(self):
        # A container outside the project would keep using the data after the move.
        a = self.source("compose")
        for shared in (a.data, a.data / "value", a.pool):
            with self.subTest(shared=shared.name):
                with self.assertRaisesRegex(rt.Refusal, "another container shares workload data"):
                    self.run_with_containers(a, [self.container("cid-web", "compose_guest-web-1", a.data, a.permit),
                                                 self.container(OTHER, "backup", shared)])
                self.untouched_source(a)

    # The source fence (quarantine).

    def test_lxc_without_its_start_check_is_not_fenced(self):
        # A container that was never given the start check could be started again by
        # hand or at boot after its data was handed over.
        a = self.setup_node("source", "lxc", True)
        self.current = a.pool
        with self.assertRaisesRegex(rt.Refusal, "LXC start gate is missing"):
            a.quarantine()
        self.untouched_source(a)

    def test_lxc_still_running_after_stop_is_not_fenced(self):
        # If lxc-stop returns but the container still runs, its data must not be
        # handed over: it would run here and on the destination.
        a = self.source("lxc")
        command = self.command

        def stubborn(args, **kw):
            if args[0] == "lxc-stop":
                return ""
            return command(args, **kw)

        self.command = stubborn
        with self.assertRaisesRegex(rt.Refusal, "source still running"):
            a.quarantine()
        self.command = command
        self.untouched_source(a)
        self.assertFalse(a.file("definition").exists())

    def test_compose_containers_left_after_down_are_not_fenced(self):
        # A container that survives "down" still uses the data about to be handed over.
        a = self.source("compose")
        command = self.command
        seen = []

        def lingering(args, **kw):
            if "down" in args:
                seen.append("down")
            if seen and args[:3] == ["docker", "ps", "-aq"] and args[-1] == "label=com.docker.compose.project=" + a.project:
                return "cid-web"
            return command(args, **kw)

        self.command = lingering
        with self.assertRaisesRegex(rt.Refusal, "Compose containers remain on source"):
            a.quarantine()
        self.command = command
        self.assertTrue(os.path.isdir(a.data_io), "the data was moved while a container still ran")
        self.assertFalse(a.file("data").exists())

    def test_compose_permission_recreated_during_the_fence_is_refused(self):
        # Something wrote a new permission between moving the old one away and the check.
        a = self.source("compose")
        move = rt.move_new

        def racing(src, dst):
            move(src, dst)
            if src == a.permit_io:
                rt.write(a.permit_io, self.workload.encode(), 0o400)

        with patch.object(rt, "move_new", racing):
            with self.assertRaisesRegex(rt.Refusal, "Compose permission still present"):
                a.quarantine()
        self.assertTrue(os.path.isdir(a.data_io))
        self.assertFalse(a.file("definition").exists())

    def test_compose_permission_back_on_a_resumed_fence_is_refused(self):
        a = self.source("compose")
        a.quarantine()
        rt.write(a.permit_io, self.workload.encode(), 0o400)
        with self.assertRaisesRegex(rt.Refusal, "Compose permission reappeared"):
            a.quarantine()

    def test_lxc_definition_back_on_a_resumed_fence_is_refused(self):
        a = self.source("lxc")
        a.quarantine()
        rt.write(a.definition_io, a.install_gate(a.template_bytes))
        with self.assertRaisesRegex(rt.Refusal, "runtime definition reappeared during quarantine"):
            a.quarantine()

    # The destination: target check, preparation and activation.

    def test_destination_check_reports_the_ports_the_project_publishes(self):
        # The agent compares these with the destination's listening sockets before a move (D-091).
        b = self.setup_node("destination", "compose", False)
        self.current = b.pool
        self.assertEqual(b.target_check()["published"], [])
        self.models[str(b.pool)]["services"]["web"]["ports"] = [
            {"mode": "ingress", "target": 80, "published": "8080", "protocol": "tcp", "host_ip": "127.0.0.1"},
            {"mode": "ingress", "target": 53, "published": "5353", "protocol": "udp"},
            {"mode": "ingress", "target": 443, "published": "443"}]
        self.assertEqual(b.target_check()["published"], ["tcp//443", "tcp/127.0.0.1/8080", "udp//5353"])

    def test_published_ports_of_another_form_are_left_out(self):
        # A port the helper cannot name exactly is not judged; it never becomes another port.
        ports = [{"published": "8000-8010"}, {"published": "80", "protocol": "sctp"}, {"published": "80", "host_ip": "host name"},
                 {"published": "80", "host_ip": 7}, {"published": ""}, {"target": 80}, "80:80", None, {"published": 8443}]
        nulls = [{"published": "81", "host_ip": None}, {"published": "82", "protocol": None}, {"published": 8443}, {"published": 443.0}]
        model = {"services": {"web": {"ports": ports}, "other": "text", "more": {"ports": "80"}, "null": {"ports": nulls}}}
        # (The agent's reader of the same list is tested on the same entries in portstop_test.go.)
        self.assertEqual(rt.published_ports(model), ["tcp//8443"])
        for model in (None, {}, {"services": None}, {"services": {"web": None}}, {"services": {"web": {"ports": "80"}}}):
            self.assertEqual(rt.published_ports(model), [])

    def test_destination_with_a_permission_fails_the_target_check(self):
        # A permission before the move means something there can already start the project.
        b = self.setup_node("destination", "compose", False)
        self.current = b.pool
        rt.write(b.permit_io, self.workload.encode(), 0o400)
        with self.assertRaisesRegex(rt.Refusal, "destination requires a registered, gated MOS stack"):
            b.target_check()

    def test_destination_with_a_permission_is_not_prepared(self):
        a, b = self.handed_over("compose")
        rt.write(b.permit_io, self.workload.encode(), 0o400)
        with self.assertRaisesRegex(rt.Refusal, "destination permission already exists"):
            b.prepare()
        self.assertFalse(b.file("prepared").exists())
        self.assertFalse(self.running[str(b.pool)])

    def test_foreign_destination_permission_does_not_start(self):
        # Only a permission naming this workload lets the project start.
        a, b = self.prepared("compose")
        rt.write(b.permit_io, b"another workload", 0o400)
        with self.assertRaisesRegex(rt.Refusal, "invalid destination permission"):
            b.activate()
        self.assertFalse(self.running[str(b.pool)], "the project started with a foreign permission")
        self.assertFalse(b.file("activated").exists())

    def test_conflicting_destination_definition_does_not_start(self):
        # A definition that appeared at the destination is not the one approved for the move.
        for kind in ("lxc", "compose"):
            with self.subTest(kind=kind):
                self.base = Path(self.tmp.name) / kind
                self.base.mkdir()
                self.stack.close()
                self.stack = base.fixture_root(self.base)
                self.stack.enter_context(patch.object(rt, "run", lambda args, **kw: self.command(args, **kw)))
                a, b = self.prepared(kind)
                if kind == "lxc":
                    rt.write(b.definition_io, b.template_bytes)
                else:
                    rt.write(b.definition_io, b"services: {changed: {}}\n", replace=True)
                with self.assertRaisesRegex(rt.Refusal, "conflicting destination definition"):
                    b.activate()
                self.assertFalse(self.running[str(b.pool)], "the workload started from a changed definition")
                self.assertFalse(b.file("activated").exists())
                if kind == "compose":
                    self.assertFalse(b.permit.exists())

    def test_replaced_destination_data_does_not_start(self):
        # Only the folder that preparation unpacked and recorded may become the workload's data.
        a, b = self.prepared("lxc")
        inert = b.file("inert")
        inert.rename(b.stage / "unpacked-aside")
        shutil.copytree(b.stage / "unpacked-aside", inert, symlinks=True)
        with self.assertRaisesRegex(rt.Refusal, "conflicting destination data"):
            b.activate()
        self.assertFalse(self.running[str(b.pool)], "the container started on data preparation did not check")
        self.assertFalse(b.definition.exists())


if __name__ == "__main__":
    unittest.main()
