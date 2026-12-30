"""Exercise the actual promotion script with an isolated fake GitHub/OCI client."""
import datetime
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

from test_release_policy import BE, FE, DIGEST, IMAGE, REPO

ROOT = Path(__file__).resolve().parents[1]
CLIENT = r'''#!/usr/bin/env python3
import json,os,sys,pathlib
e=os.environ; root=pathlib.Path(e["FAKE_ROOT"]); args=sys.argv[1:]; name=pathlib.Path(sys.argv[0]).name
with (root/"calls").open("a") as log: log.write(name+" "+ " ".join(args)+"\n")
candidate={"version":"0.5.0","rc_number":1,"backend_commit":e["BACKEND"],"frontend_commit":e["FRONTEND"],"image":"ghcr.io/alekseylobanov/potampad","digest":e["DIGEST"],"workflow_run":42}
if name=="gh":
 if args[:2]==["api","--paginate"]: sys.exit(0)
 if args[0]=="api":
  path=args[1]
  if "/actions/runs/" in path:
   print(json.dumps({"id":42,"head_sha":e["BACKEND"],"head_branch":"master","event":"workflow_dispatch","path":".github/workflows/candidate.yml","conclusion":"success","updated_at":"2026-01-01T00:00:00Z","repository":{"full_name":"AlekseyLobanov/potampad"}}))
  elif "/contents/VERSION" in path: print("0.5.0")
  elif "/contents/frontend.lock" in path: print(e["FRONTEND"])
  elif "/contents/compose.yaml" in path: print("services: {}")
  elif "/git/refs" in path: (root/"git-state").write_text(e["BACKEND"])
 elif args[:2]==["run","download"]:
  dest=pathlib.Path(args[args.index("--dir")+1]); dest.mkdir(exist_ok=True)
  (dest/"candidate.json").write_text(json.dumps(candidate)); (dest/"sbom.cdx.json").write_text("{}")
 elif args[:2]==["release","download"]: sys.exit(1)
elif name=="git":
 if (root/"git-state").exists(): print((root/"git-state").read_text()+"\trefs/tags/v0.5.0")
elif name=="docker":
 if "inspect" in args:
  tag=args[-1]
  if tag.endswith(":0.5.0") and not (root/"stable").exists():
   print("manifest unknown",file=sys.stderr);sys.exit(1)
  print("Digest:    "+((root/"stable").read_text() if tag.endswith(":0.5.0") else e["DIGEST"]))
 elif "create" in args:
  if any(a.endswith(":0.5.0") for a in args): (root/"stable").write_text(e["DIGEST"])
'''


class PromotionScript(unittest.TestCase):
    def run_case(self, conflict=False):
        with tempfile.TemporaryDirectory() as work:
            root=Path(work)
            for name in ("gh","git","docker"):
                path=root/name; path.write_text(CLIENT); path.chmod(0o700)
            python=root/"python3"
            python.write_text("#!"+sys.executable+"\nimport os,sys,pathlib\n"
                              "if len(sys.argv)>1 and sys.argv[1]=='scripts/registry_manifest.py':\n"
                              " root=pathlib.Path(os.environ['FAKE_ROOT']); ref=sys.argv[2]\n"
                              " if ref.startswith('sha256:'): print(ref)\n"
                              " elif (root/'stable').exists(): print((root/'stable').read_text())\n"
                              "else: os.execv("+repr(sys.executable)+",["+repr(sys.executable)+",*sys.argv[1:]])\n")
            python.chmod(0o700)
            if conflict: (root/"stable").write_text("sha256:"+"d"*64)
            env=dict(os.environ,PATH=f"{root}:{os.environ['PATH']}",FAKE_ROOT=work,
                     VERSION="0.5.0",BACKEND=BE,FRONTEND=FE,DIGEST=DIGEST,RUN_ID="42",
                     ACCEPTED_AT=datetime.datetime.now(datetime.timezone.utc).isoformat(),
                     RELEASE_NOTES="Public notes",MIGRATION_NOTES="None",ROLLBACK_NOTES="Compatible",
                     GH_TOKEN="test",GITHUB_ACTOR="test")
            result=subprocess.run(["sh","scripts/promote-release.sh","promote"],cwd=ROOT,
                                  env=env,capture_output=True,text=True)
            calls=(root/"calls").read_text()
            if conflict:
                self.assertNotEqual(result.returncode,0)
                self.assertNotIn("imagetools create",calls)
                self.assertNotIn("git/refs",calls)
            else:
                self.assertEqual(result.returncode,0,result.stderr)
                self.assertIn("imagetools create",calls)
                self.assertNotIn("docker build ",calls)
                self.assertEqual((root/"stable").read_text(),DIGEST)
                self.assertEqual((root/"git-state").read_text(),BE)

    def test_conflict_blocks_writes(self):
        self.run_case(True)

    def test_promotion_uses_existing_digest(self):
        self.run_case()

    def test_shared_queue(self):
        for name in ("candidate.yml","release.yml"):
            workflow=(ROOT/".github/workflows"/name).read_text()
            self.assertIn("group: potampad-release-registry",workflow)
            self.assertIn("cancel-in-progress: false",workflow)
