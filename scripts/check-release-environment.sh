#!/bin/sh
set -eu
case "$1" in public-candidate|public-release) ;; *) exit 2 ;; esac
gh api "repos/AlekseyLobanov/potampad/environments/$1" | python3 -c '
import json,sys
env=json.load(sys.stdin)
assert env.get("deployment_branch_policy",{}).get("protected_branches") is True
assert any(rule.get("type") == "required_reviewers" and rule.get("reviewers") for rule in env.get("protection_rules",[]))
'
