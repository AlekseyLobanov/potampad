import datetime
import hashlib
import json
import unittest

from release_policy import validate_acceptance, validate_candidate, validate_run, verify_existing, newest

BE="a"*40
FE="b"*40
DIGEST="sha256:"+"c"*64
REPO="AlekseyLobanov/potampad"
IMAGE="ghcr.io/alekseylobanov/potampad"


class ReleasePolicy(unittest.TestCase):
    def setUp(self):
        self.now=datetime.datetime.now(datetime.timezone.utc)
        self.candidate={"version":"0.5.0","rc_number":1,"backend_commit":BE,
                        "frontend_commit":FE,"image":IMAGE,"digest":DIGEST,"workflow_run":42,"workflow_attempt":1,"sbom_sha256":"d"*64}
        self.run={"id":42,"head_sha":BE,"head_branch":"master","event":"workflow_dispatch",
                  "path":".github/workflows/candidate.yml","conclusion":"success","status":"completed","run_attempt":1,
                  "updated_at":(self.now-datetime.timedelta(minutes=1)).isoformat(),
                  "repository":{"full_name":REPO}}

    def test_candidate(self):
        validate_candidate(self.candidate,"0.5.0",BE,FE,DIGEST,42,1)
        for key,value in (("backend_commit",FE),("frontend_commit",BE),("digest","sha256:"+"d"*64)):
            with self.assertRaises(ValueError):
                validate_candidate({**self.candidate,key:value},"0.5.0",BE,FE,DIGEST,42,1)
        with self.assertRaises(ValueError):
            validate_candidate(self.candidate,"0.5.0",BE,FE,DIGEST,42,2)

    def test_owner_approved_acceptance(self):
        decision = {key: self.candidate[key] for key in ("version", "rc_number", "backend_commit", "frontend_commit", "digest", "workflow_run", "workflow_attempt")}
        decision.update(status="pass", accepted_at=self.now.isoformat(), evidence_hash="e"*64, assessment_hash="f"*64)
        raw=json.dumps(decision)
        checksum=hashlib.sha256(raw.encode()).hexdigest()
        self.assertEqual(validate_acceptance(raw,self.candidate,self.run,self.now,checksum),checksum)
        for key,value in (("status","fail"),("workflow_attempt",2),("rc_number",2),("accepted_at",(self.now-datetime.timedelta(days=8)).isoformat()),("accepted_at",(self.now+datetime.timedelta(minutes=1)).isoformat())):
            with self.assertRaises(ValueError):
                validate_acceptance(json.dumps({**decision,key:value}),self.candidate,self.run,self.now)
        with self.assertRaises(ValueError):
            validate_acceptance(raw,self.candidate,self.run,self.now,"0"*64)
        # A fresh-looking decision cannot replace the owner-approved bytes.
        changed=json.dumps({**decision,"evidence_hash":"0"*64})
        with self.assertRaises(ValueError):
            validate_acceptance(changed,self.candidate,self.run,self.now,checksum)
        with self.assertRaises(ValueError):
            validate_acceptance(raw,self.candidate,{**self.run,"updated_at":(self.now+datetime.timedelta(minutes=1)).isoformat()},self.now)

    def test_workflow(self):
        validate_run(self.run,42,BE)
        validate_run({**self.run,"head_branch":"release/0.5"},42,BE,"0.5.1")
        with self.assertRaises(ValueError): validate_run({**self.run,"head_branch":"release/0.4"},42,BE,"0.5.1")
        for key,value in (("path",".github/workflows/fake.yml"),("head_sha",FE),("head_branch","feature")):
            with self.assertRaises(ValueError):
                validate_run({**self.run,key:value},42,BE)

    def test_conflicts(self):
        verify_existing(None,None,BE,DIGEST)
        verify_existing(BE,DIGEST,BE,DIGEST)
        with self.assertRaises(ValueError): verify_existing(FE,DIGEST,BE,DIGEST)
        with self.assertRaises(ValueError): verify_existing(BE,"sha256:"+"d"*64,BE,DIGEST)
        self.assertFalse(newest("0.4.9",["v0.5.0","v0.4.8"]))
        self.assertTrue(newest("0.5.0",["v0.4.9"]))
