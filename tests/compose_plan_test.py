"""Portable MOS project projections and destination path confinement."""
import copy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "runtime"))
from compose_plan import deployment, no_project_name, project_name, project_spec, Refusal
import os
import tempfile


class ComposePlan(unittest.TestCase):
    def test_projection(self):
        with tempfile.TemporaryDirectory(dir=os.environ["NC_TEST_TMP"]) as tmp:
            data = Path(tmp)/"data"
            data.mkdir()
            digest = "example/app@sha256:" + "2"*64
            model={"name":"compose_app","networks":{"default":{"name":"compose_app_default"}},
                   "volumes":{"db":{"name":"compose_app_db"}},
                   "services":{"web":{"image":digest,"restart":"unless-stopped","networks":{"default":None},
                   "ports":[{"target":80,"published":"8080","protocol":"tcp","mode":"ingress"}],
                   "volumes":[{"type":"bind","source":str(data),"target":"/www"},
                              {"type":"volume","source":"db","target":"/db"}]}}}
            spec=project_spec(model,data,Path(tmp)/"local-permit","app")
            remote=Path(tmp)/"remote"
            permit=Path(tmp)/"remote-permit"
            images=[]
            document=json.loads(deployment(spec,remote,permit,images.append))
            self.assertEqual(images,[digest])
            mounts=document["services"]["web"]["volumes"]
            self.assertEqual(mounts[0]["source"],str(remote))
            self.assertFalse(mounts[0]["bind"]["create_host_path"])
            self.assertEqual(mounts[1]["type"],"volume")
            self.assertEqual(mounts[2],dict(type="bind",source=str(permit),target="/run/nodecontrol.permit",read_only=True,bind={"create_host_path":False}))
            for change in ({"privileged":True},{"devices":[]},{"environment":{"TEST":"fixture"}},{"network_mode":"host"}):
                edited=copy.deepcopy(model)
                edited["services"]["web"].update(change)
                with self.assertRaises(Refusal):project_spec(edited,data,permit,"app")
                packet=copy.deepcopy(spec)
                packet["services"]["web"].update(change)
                with self.assertRaises(Refusal):deployment(packet,remote,permit,images.append)
            for path in ("../other","/outside","./../other"):
                packet=copy.deepcopy(spec)
                packet["services"]["web"]["volumes"][0]["source"]=path
                with self.assertRaises(Refusal):deployment(packet,remote,permit,images.append)


    def test_project_name_is_the_one_mos_uses(self):
        # HARDENING H6 (platform review D3): MOS's Compose derives the project
        # from the folder compose_<stack>, in lower case.
        for name in ("app", "my-app", "a_1", "0x"):
            self.assertEqual(project_name(name), "compose_" + name)
        for name in ("MyApp", "APP", "my.app", "-app", "app/x", ""):
            with self.assertRaisesRegex(Refusal, "lower-case name|not supported"):
                project_name(name)
        no_project_name(b"services:\n  web:\n    image: x\n    container_name: name\n")
        for text in (b"name: other\nservices: {}\n", b"services: {}\nname : x\n", b"\"name\": other\nservices: {}\n",
                     b"'name': other\n", b"\xef\xbb\xbfname: other\nservices: {}\n"):
            with self.assertRaisesRegex(Refusal, "top-level name"):
                no_project_name(text)

    def test_only_one_top_level_shape(self):
        # CANDFIX round 2, R-05: YAML forms a text search let through, each
        # read by Compose as a top-level name.
        for text in (b" name: compose_web\n services:\n  web:\n   image: x\n",
                     b"{name: compose_web, services: {web: {image: x}}}\n",
                     b'{"name": "compose_web", "services": {}}\n',
                     b"? name\n: compose_web\nservices: {}\n",
                     b"!!str name: compose_web\nservices: {}\n",
                     b"&a name: compose_web\nservices: {}\n",
                     b'"n\\x61me": compose_web\nservices: {}\n',
                     b'"\\u006eame": compose_web\nservices: {}\n',
                     b"<<: {name: compose_web}\nservices: {}\n",
                     b"x-ext: &ext {name: compose_web}\n<<: *ext\nservices: {}\n",
                     b"services: {}\rname: compose_web\r",
                     "services: {}\u0085name: compose_web\n".encode(),
                     "services: {}\u2028name: compose_web\n".encode(),
                     "services: {}\u2029name: compose_web\n".encode(),
                     b"--- {name: compose_web}\n",
                     b"services: {}\n---\nname: compose_web\n",
                     b"%YAML 1.2\n---\nname: compose_web\n",
                     b"\tname: compose_web\n",
                     b"services: {}\n# \xff not UTF-8\n"):
            with self.assertRaisesRegex(Refusal, "top-level name"):
                no_project_name(text)
        for text in (b"# a comment\n---\nservices:\n  web:\n    image: x\n    labels:\n      name: x\n",
                     b"services:\r\n  web:\r\n    image: x\r\n",
                     b"\xef\xbb\xbfservices: {web: {image: x}}\nvolumes: {}\n",
                     b"x-common: &c\n  restart: always\nservices:\n  web:\n    <<: *c\n    image: x\n",
                     b"services:\n  web:\n    image: x\n    command: |\n      echo name: x\n"):
            no_project_name(text)


if __name__=="__main__":
    unittest.main()
