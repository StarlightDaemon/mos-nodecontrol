"""Portable MOS project projections and destination path confinement."""
import copy
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "runtime"))
from compose_plan import deployment, project_spec, Refusal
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


if __name__=="__main__":
    unittest.main()
