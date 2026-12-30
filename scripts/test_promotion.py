"""Exercise the actual promotion script with an isolated fake GitHub/OCI client."""
import datetime
import hashlib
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
import json,os,sys,pathlib,shutil,hashlib
e=os.environ; root=pathlib.Path(e["FAKE_ROOT"]); args=sys.argv[1:]; name=pathlib.Path(sys.argv[0]).name
with (root/"calls").open("a") as log: log.write(name+" "+ " ".join(args)+"\n")
sbom=b'{"bomFormat":"CycloneDX","components":[]}'
candidate={"version":"0.5.0","rc_number":1,"backend_commit":e["BACKEND"],"frontend_commit":e["FRONTEND"],"image":"ghcr.io/alekseylobanov/potampad","digest":e["DIGEST"],"workflow_run":42,"workflow_attempt":1,"sbom_sha256":hashlib.sha256(sbom).hexdigest()}
if name=="gh":
 if args[:2]==["api","--paginate"]:
  if (root/"release-state").exists():
   assets=[{"name":p.name} for p in (root/"assets").glob("*")]
   print(json.dumps({"tag_name":"v0.5.0","draft":(root/"release-state").read_text()=="draft","assets":assets,"body":(root/"notes").read_text(),"prerelease":False}))
  sys.exit(0)
 if args[0]=="api":
  path=args[1]
  if "/actions/runs/" in path:
   print(json.dumps({"id":42,"head_sha":e["BACKEND"],"head_branch":"master","event":"workflow_dispatch","path":".github/workflows/candidate.yml","conclusion":"success","status":"completed","run_attempt":2 if e.get("RERUN")=="yes" else 1,"updated_at":"2026-01-01T00:00:00Z","repository":{"full_name":"AlekseyLobanov/potampad"}}))
  elif "/contents/VERSION" in path: print("0.5.0")
  elif "/contents/frontend.lock" in path: print(e["FRONTEND"])
  elif "/git/refs" in path:
   if e.get("FAIL_REF")=="yes": sys.exit(1)
   (root/"git-state").write_text(e["BACKEND"])
 elif args[:2]==["run","download"]:
  dest=pathlib.Path(args[args.index("--dir")+1]); dest.mkdir(exist_ok=True)
  (dest/"candidate.json").write_text(json.dumps(candidate)); (dest/"sbom.cdx.json").write_bytes(sbom if e.get("TAMPER_SBOM")!="yes" else b"{}")
 elif args[:2]==["release","create"]:
  (root/"release-state").write_text("draft")
  (root/"assets").mkdir(exist_ok=True)
  (root/"notes").write_text(pathlib.Path(args[args.index("--notes-file")+1]).read_text())
 elif args[:2]==["release","upload"]:
  for item in args[3:]:
   if item.startswith("--"): break
   asset=root/"assets"/pathlib.Path(item).name
   if asset.exists(): sys.exit(1)
   if e.get("INTERRUPT")=="yes" and asset.name=="potampad-linux-amd64": sys.exit(1)
   shutil.copyfile(item,asset)
 elif args[:2]==["release","edit"]:
  if "--draft=false" in args: (root/"release-state").write_text("published")
 elif args[:2]==["release","download"]:
  asset=args[args.index("--pattern")+1]
  shutil.copyfile(root/"assets"/asset,pathlib.Path(args[args.index("--dir")+1])/asset)
elif name=="git":
 if (root/"git-state").exists(): print((root/"git-state").read_text()+"\trefs/tags/v0.5.0")
 if e.get("NEWER")=="yes" and len(args)==3: print(e["FRONTEND"]+"\trefs/tags/v0.6.0")
elif name=="docker":
 if args[0]=="create":
  assert args[1:]==["--platform","linux/amd64","--network","none","--read-only",e["IMAGE_REF"],"version","--json"]
  print("fake-container")
 elif args[0]=="cp":
  assert args[1]=="fake-container:/potampad"
  dest=pathlib.Path(args[2]); dest.write_bytes(b"complete-image-binary"); dest.chmod(0o755)
 elif args[0]=="rm":
  assert args[1]=="fake-container"
 elif args[0]=="start":
  assert args[1:]==["-a","fake-container"]
  print(json.dumps({"version":"0.5.0","backend_commit":e["BACKEND"],"frontend_commit":"f"*40 if e.get("BAD_BINARY")=="yes" else e["FRONTEND"]}))
 elif "inspect" in args:
  tag=args[-1]
  if tag.endswith(":0.5.0") and not (root/"stable").exists():
   print("manifest unknown",file=sys.stderr);sys.exit(1)
  print("Digest:    "+((root/"stable").read_text() if tag.endswith(":0.5.0") else e["DIGEST"]))
 elif "create" in args:
  if any(a.endswith(":0.5.0") for a in args): (root/"stable").write_text(e["DIGEST"])
elif name=="readelf":
 assert pathlib.Path(args[1]).read_bytes()==b"complete-image-binary"
 print("Class: ELF64\nMachine: "+("AArch64" if e.get("BAD_ARCH")=="yes" else "Advanced Micro Devices X86-64"))
'''


class PromotionScript(unittest.TestCase):
    def run_case(self, conflict=False, concurrent=False, unapproved=False, tamper_sbom=False, rerun=False, fail_ref=False, interrupted=False, newer=False, bad_binary=False, bad_arch=False, extra_asset=False, altered_asset=False, legacy_notes=False):
        with tempfile.TemporaryDirectory() as work:
            root=Path(work)
            for name in ("gh","git","docker","readelf"):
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
                     TAMPER_SBOM="yes" if tamper_sbom else "no", RERUN="yes" if rerun else "no",
                     FAIL_REF="yes" if fail_ref else "no", NEWER="yes" if newer else "no",
                     IMAGE_REF=f"{IMAGE}@{DIGEST}", BAD_BINARY="yes" if bad_binary else "no", BAD_ARCH="yes" if bad_arch else "no",
                     RELEASE_NOTES="Public notes **Markdown** {{VERSION}}",MIGRATION_NOTES="None",ROLLBACK_NOTES="Compatible",
                     GH_TOKEN="test",GITHUB_ACTOR="test")
            decision={"version":"0.5.0","rc_number":1,"backend_commit":BE,"frontend_commit":FE,"digest":DIGEST,"workflow_run":42,"workflow_attempt":1,"accepted_at":datetime.datetime.now(datetime.timezone.utc).isoformat(),"status":"pass","evidence_hash":"e"*64,"assessment_hash":"f"*64}
            env["ACCEPTANCE_JSON"]=json.dumps(decision,separators=(",",":"))
            env["APPROVED_ACCEPTANCE_SHA256"]="0"*64 if unapproved else hashlib.sha256(env["ACCEPTANCE_JSON"].encode()).hexdigest()
            command=["sh","scripts/promote-release.sh","promote"]
            if concurrent:
                # Model the shared CI resource group using an exclusive lock.
                command=["flock",str(root/"publication.lock"),*command]
                processes=[subprocess.Popen(command,cwd=ROOT,env=env,stdout=subprocess.PIPE,
                                            stderr=subprocess.PIPE,text=True) for _ in range(2)]
                for process in processes:
                    _,error=process.communicate(timeout=30)
                    self.assertEqual(process.returncode,0,error)
                result=subprocess.CompletedProcess(command,0,stderr="")
            else:
                if interrupted or extra_asset or altered_asset or legacy_notes:
                    failure=subprocess.run(command,cwd=ROOT,env={**env,"INTERRUPT":"yes"},capture_output=True,text=True)
                    self.assertNotEqual(failure.returncode,0)
                    self.assertEqual((root/"release-state").read_text(),"draft")
                    self.assertTrue((root/"assets"/"digest.txt").is_file())
                    if extra_asset:
                        (root/"assets"/"compose.yaml").write_text("unexpected")
                    if legacy_notes:
                        (root/"notes").write_text("Previously generated release notes\n")
                    if altered_asset:
                        (root/"assets"/"digest.txt").write_text("wrong digest")
                result=subprocess.run(command,cwd=ROOT,env=env,capture_output=True,text=True)
            calls=(root/"calls").read_text()
            if extra_asset or altered_asset or legacy_notes:
                self.assertNotEqual(result.returncode,0)
                self.assertEqual((root/"release-state").read_text(),"draft")
                self.assertNotIn("release edit",calls)
            elif conflict or unapproved or tamper_sbom or rerun or fail_ref or bad_binary or bad_arch:
                self.assertNotEqual(result.returncode,0)
                self.assertNotIn("imagetools create",calls)
                if not fail_ref:
                    self.assertNotIn("git/refs",calls)
            else:
                self.assertEqual(result.returncode,0,result.stderr)
                self.assertIn("imagetools create",calls)
                self.assertNotIn("docker build ",calls)
                self.assertEqual((root/"stable").read_text(),DIGEST)
                self.assertEqual((root/"git-state").read_text(),BE)
                self.assertEqual((root/"release-state").read_text(),"published")
                self.assertEqual({asset.name for asset in (root/"assets").iterdir()}, {"digest.txt", "potampad-linux-amd64"})
                self.assertEqual((root/"assets"/"digest.txt").read_text(),DIGEST+"\n")
                self.assertEqual((root/"assets"/"potampad-linux-amd64").read_bytes(),b"complete-image-binary")
                notes=(root/"notes").read_text()
                self.assertIn("Public notes **Markdown** {{VERSION}}",notes)
                self.assertEqual(notes.count("POTAMPAD_IMAGE="),1)
                self.assertIn(f"POTAMPAD_IMAGE={IMAGE}@{DIGEST}\n",notes)
                self.assertIn("/v0.5.0/compose.yaml",notes)
                self.assertIn(f"/tree/{BE}",notes)
                self.assertIn(f"/tree/{FE}",notes)
                self.assertIn("/actions/runs/42/attempts/1",notes)
                self.assertTrue(notes.endswith("\n") and not notes.endswith("\n\n"))
                retry=subprocess.run(["sh","scripts/promote-release.sh","promote"],cwd=ROOT,env=env,capture_output=True,text=True)
                self.assertEqual(retry.returncode,0,retry.stderr)
                self.assertEqual((root/"notes").read_text(),notes)
                self.assertEqual((root/"calls").read_text().count("release create"),1)
                if newer:
                    self.assertNotIn("imagetools create --prefer-index=false --tag ghcr.io/alekseylobanov/potampad:latest",calls)
                    self.assertIn("--latest=false",calls)
                if interrupted or concurrent:
                    self.assertEqual(calls.count("imagetools create --prefer-index=false --tag ghcr.io/alekseylobanov/potampad:0.5.0"),1)
                    self.assertEqual(calls.count("git/refs"),1)
                    self.assertEqual(calls.count("release create"),1)

    def test_conflict_blocks_writes(self):
        self.run_case(True)

    def test_unapproved_decision_blocks_writes(self):
        self.run_case(unapproved=True)

    def test_tampered_sbom_blocks_writes(self):
        self.run_case(tamper_sbom=True)

    def test_rerun_cannot_use_old_attempt(self):
        self.run_case(rerun=True)

    def test_tag_permission_blocks_registry_write(self):
        self.run_case(fail_ref=True)

    def test_resume_partial_draft_without_reuploading_assets(self):
        self.run_case(interrupted=True)

    def test_old_patch_does_not_change_latest(self):
        self.run_case(newer=True)

    def test_promotion_uses_existing_digest(self):
        self.run_case()

    def test_wrong_binary_identity_blocks_writes(self):
        self.run_case(bad_binary=True)

    def test_wrong_binary_architecture_blocks_writes(self):
        self.run_case(bad_arch=True)

    def test_unexpected_release_asset_blocks_retry(self):
        self.run_case(extra_asset=True)

    def test_changed_release_asset_blocks_retry(self):
        self.run_case(altered_asset=True)

    def test_legacy_notes_block_retry(self):
        self.run_case(legacy_notes=True)

    def test_concurrent_retry_is_idempotent(self):
        self.run_case(concurrent=True)

    def test_shared_queue(self):
        for name in ("candidate.yml","release.yml"):
            workflow=(ROOT/".github/workflows"/name).read_text()
            self.assertIn("group: potampad-release-registry",workflow)
            self.assertIn("cancel-in-progress: false",workflow)
