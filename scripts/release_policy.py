"""Pure validations for the protected candidate and promotion workflows."""
import datetime
import hashlib
import json
import re

REPOSITORY = "AlekseyLobanov/potampad"
IMAGE = "ghcr.io/alekseylobanov/potampad"
HEX256 = re.compile(r"[0-9a-f]{64}")
SHA = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
VERSION = re.compile(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)")


def version_tuple(version):
    if not VERSION.fullmatch(version):
        raise ValueError("invalid stable SemVer")
    return tuple(map(int, version.split(".")))


def validate_candidate(candidate, version, backend, frontend, digest, run, attempt):
    version_tuple(version)
    if not SHA.fullmatch(backend) or not SHA.fullmatch(frontend) or not DIGEST.fullmatch(digest):
        raise ValueError("invalid immutable identity")
    expected = {"version": version, "backend_commit": backend, "frontend_commit": frontend,
                "digest": digest, "workflow_run": run, "workflow_attempt": attempt, "image": IMAGE}
    if any(candidate.get(key) != value for key, value in expected.items()):
        raise ValueError("candidate identity mismatch")
    if type(candidate.get("rc_number")) is not int or candidate["rc_number"] < 1:
        raise ValueError("invalid RC number")
    if type(attempt) is not int or attempt < 1 or not HEX256.fullmatch(candidate.get("sbom_sha256", "")):
        raise ValueError("invalid candidate attempt or SBOM checksum")


def validate_acceptance(raw, candidate, run, now, approved_hash=None):
    decision = json.loads(raw)
    fields = {"version", "rc_number", "backend_commit", "frontend_commit", "digest",
              "workflow_run", "workflow_attempt", "accepted_at", "status", "evidence_hash", "assessment_hash"}
    if set(decision) != fields or decision["status"] != "pass":
        raise ValueError("invalid acceptance decision")
    identity = fields - {"accepted_at", "status", "evidence_hash", "assessment_hash"}
    if any(decision[key] != candidate[key] for key in identity):
        raise ValueError("acceptance candidate identity mismatch")
    if not all(type(decision[key]) is int for key in ("rc_number", "workflow_run", "workflow_attempt")):
        raise ValueError("invalid acceptance numeric identity")
    if not all(HEX256.fullmatch(decision[key]) for key in ("evidence_hash", "assessment_hash")):
        raise ValueError("invalid acceptance evidence checksum")
    accepted = datetime.datetime.fromisoformat(decision["accepted_at"].replace("Z", "+00:00"))
    completed = datetime.datetime.fromisoformat(run["updated_at"].replace("Z", "+00:00"))
    if accepted.tzinfo is None or not completed <= accepted <= now or now - accepted > datetime.timedelta(days=7):
        raise ValueError("acceptance is expired or invalid")
    checksum = hashlib.sha256(raw.encode()).hexdigest()
    if approved_hash is not None and checksum != approved_hash:
        raise ValueError("acceptance is not the current owner-approved decision")
    return checksum


def validate_run(run, identifier, backend, version=None):
    expected = {"id": identifier, "head_sha": backend,
                "event": "workflow_dispatch", "path": ".github/workflows/candidate.yml",
                "conclusion": "success", "status": "completed"}
    if any(run.get(key) != value for key, value in expected.items()):
        raise ValueError("untrusted candidate workflow run")
    if type(run.get("run_attempt")) is not int or run["run_attempt"] < 1:
        raise ValueError("invalid candidate run attempt")
    allowed={"master"}
    if version is not None:
        major,minor,_=version_tuple(version)
        allowed.add(f"release/{major}.{minor}")
    if run.get("head_branch") not in allowed:
        raise ValueError("untrusted candidate branch")
    if run.get("repository", {}).get("full_name") != REPOSITORY:
        raise ValueError("wrong repository")


def verify_existing(git_commit, registry_digest, backend, digest):
    if git_commit is not None and git_commit != backend:
        raise ValueError("version Git tag conflict")
    if registry_digest is not None and registry_digest != digest:
        raise ValueError("version registry tag conflict")


def newest(version, tags):
    target = version_tuple(version)
    return all(target >= version_tuple(tag[1:]) for tag in tags
               if tag.startswith("v") and VERSION.fullmatch(tag[1:]))
