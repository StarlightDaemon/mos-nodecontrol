"""Containers that share a network are refused across the move boundary, in both directions (OL-066)."""
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "runtime"))
import runtime_test as base  # noqa: E402  (the offline fixture of the move tests)
from compose_plan import Refusal as PlanRefusal, project_spec  # noqa: E402

rt = base.rt
WEB = "a" * 64
DB = "b" * 64
SIDE = "c" * 64


def container(cid, name, mode="bridge"):
    return {"Id": cid, "Name": "/" + name, "HostConfig": {"NetworkMode": mode}, "Mounts": []}


class Check(unittest.TestCase):
    members = {WEB: "/compose_site-web-1", DB: "/compose_site-db-1"}

    def refused(self, containers, *names):
        with self.assertRaises(rt.Refusal) as caught:
            rt.check_shared_networks(self.members, containers)
        for name in names:
            self.assertIn(name, str(caught.exception))
        return str(caught.exception)

    def test_child_outside_parent_inside(self):
        # A container that stays uses the network of one that moves: by name, full ID or short ID.
        for ref in ("compose_site-web-1", WEB, WEB[:12]):
            message = self.refused([container(WEB, "compose_site-web-1"), container(SIDE, "vpn-client", "container:" + ref)],
                                   "vpn-client", "in this project")
            self.assertIn("leave it without a network", message)

    def test_child_inside_parent_outside(self):
        message = self.refused([container(WEB, "compose_site-web-1", "container:" + SIDE), container(SIDE, "gluetun")],
                               "compose_site-web-1", "not part of the move")
        self.assertIn(SIDE, message)  # a parent named by ID is shown as given
        self.refused([container(WEB, "compose_site-web-1", "container:gluetun")], "compose_site-web-1", "gluetun")

    def test_pairs_on_one_side_pass(self):
        rt.check_shared_networks(self.members, [container(DB, "compose_site-db-1", "container:" + WEB), container(WEB, "compose_site-web-1")])
        rt.check_shared_networks(self.members, [container(SIDE, "a"), container("d" * 64, "b", "container:a")])
        rt.check_shared_networks(self.members, [container(SIDE, "x", "host"), container(WEB, "y", "none"), container(DB, "z", "default")])
        rt.check_shared_networks(self.members, [{"Id": SIDE}, {}])

    def test_short_ids_are_not_guessed(self):
        # A reference shorter than 12 hex characters is a name, not an ID prefix.
        rt.check_shared_networks(self.members, [container(SIDE, "x", "container:" + WEB[:6])])

    def test_hostile_names_are_not_repeated(self):
        message = self.refused([container(WEB, "compose_site-web-1", "container:<script>alert(1)</script>")], "another container")
        self.assertNotIn("<script>", message)
        message = self.refused([container(WEB, "compose_site-web-1"), {"Id": SIDE, "Name": "/x\ny", "HostConfig": {"NetworkMode": "container:" + WEB}}],
                               "another container")
        self.assertNotIn("\n", message)


class Preparation(unittest.TestCase):
    def test_network_mode_refused_with_both_names(self):
        with tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"]) as tmp:
            data = Path(tmp) / "data"
            data.mkdir()
            digest = "example/app@sha256:" + "2" * 64
            for mode, parent in (("container:gluetun", "gluetun"), ("service:vpn", "vpn")):
                model = {"name": "compose_app", "services": {"web": {"image": digest, "network_mode": mode}}}
                with self.assertRaises(PlanRefusal) as caught:
                    project_spec(model, data, Path(tmp) / "permit", "app")
                self.assertIn("container web in this project uses the network of " + parent, str(caught.exception))
            # Other network modes keep the general refusal they had.
            model = {"name": "compose_app", "services": {"web": {"image": digest, "network_mode": "host"}}}
            with self.assertRaisesRegex(PlanRefusal, "outside the graphical portability profile"):
                project_spec(model, data, Path(tmp) / "permit", "app")


class MoveCheck(base.Moves):
    """The source check at move time refuses a container that stays and uses a project container's network."""

    test_lxc = test_compose = test_lxc_activation_receipt_retry = test_compose_activation_receipt_retry = None
    test_archive_workers = test_hostile_namespace = None

    def run_check(self, others):
        project = {"cid-web": container("cid-web", "compose_guest-web-1")}
        everything = {**project, **others}

        def command(args, **kw):
            if args[:3] == ["docker", "ps", "-aq"]:
                if args[-1] == "label=com.docker.compose.project=compose_guest":
                    return "\n".join(project)
                if args[-1] == "--no-trunc":
                    return "\n".join(everything)
            if args[:2] == ["docker", "inspect"] and args[-1] in everything:
                return json.dumps([everything[args[-1]]])
            return self.command(args, **kw)

        with base.fixture_root(self.base), patch.object(rt, "run", command):
            a = self.setup_node("source", "compose", True)
            self.current = a.pool
            a.source_check()

    def test_child_that_stays_is_refused(self):
        with self.assertRaises(rt.Refusal) as caught:
            self.run_check({"cid-vpn": container("cid-vpn", "vpn-client", "container:compose_guest-web-1")})
        self.assertIn("container vpn-client on this server uses the network of compose_guest-web-1 in this project", str(caught.exception))

    def test_unrelated_containers_pass(self):
        self.run_check({"cid-other": container("cid-other", "other")})


if __name__ == "__main__":
    unittest.main()
