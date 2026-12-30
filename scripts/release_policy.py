"""Pure validations for the protected candidate and promotion workflows."""
import datetime
import re

REPOSITORY = "AlekseyLobanov/potampad"
IMAGE = "ghcr.io/alekseylobanov/potampad"
SHA = re.compile(r"[0-9a-f]{40}")
DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
VERSION = re.compile(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)")


def version_tuple(version):
    if not VERSION.fullmatch(version):
        raise ValueError("invalid stable SemVer")
    return tuple(map(int, version.split(".")))


def validate_candidate(candidate, version, backend, frontend, digest, run, accepted_at, now):
    version_tuple(version)
    if not SHA.fullmatch(backend) or not SHA.fullmatch(frontend) or not DIGEST.fullmatch(digest):
        raise ValueError("invalid immutable identity")
    expected = {"version": version, "backend_commit": backend, "frontend_commit": frontend,
                "digest": digest, "workflow_run": run, "image": IMAGE}
    if any(candidate.get(key) != value for key, value in expected.items()):
        raise ValueError("candidate identity mismatch")
    if type(candidate.get("rc_number")) is not int or candidate["rc_number"] < 1:
        raise ValueError("invalid RC number")
    accepted = datetime.datetime.fromisoformat(accepted_at.replace("Z", "+00:00"))
    if accepted.tzinfo is None or not datetime.timedelta(0) <= now - accepted <= datetime.timedelta(days=7):
        raise ValueError("acceptance is expired or invalid")


def validate_run(run, identifier, backend, version=None):
    expected = {"id": identifier, "head_sha": backend,
                "event": "workflow_dispatch", "path": ".github/workflows/candidate.yml",
                "conclusion": "success"}
    if any(run.get(key) != value for key, value in expected.items()):
        raise ValueError("untrusted candidate workflow run")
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
