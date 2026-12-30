#!/bin/sh
set -eu
case "$1" in public-candidate|public-release) ;; *) exit 2 ;; esac
python3 - "$1" <<'PYENV'
import json,subprocess,sys
name=sys.argv[1]
path=f"repos/AlekseyLobanov/potampad/environments/{name}"
def read(path):
    return json.loads(subprocess.check_output(["gh","api",path],text=True))
policy=read(path).get("deployment_branch_policy") or {}
if policy.get("protected_branches") is True:
    raise SystemExit(0)
if policy.get("custom_branch_policies") is not True:
    raise SystemExit("release environment must restrict permitted branches")
response=read(path+"/deployment-branch-policies?per_page=100")
entries=response["branch_policies"]
expected={"master","release/*"} if name=="public-candidate" else {"master"}
if (response["total_count"] != len(entries) or len(entries) != len(expected) or
        any(entry.get("type","branch") != "branch" for entry in entries) or
        {entry["name"] for entry in entries} != expected):
    raise SystemExit("unexpected release environment branch policy")
PYENV
