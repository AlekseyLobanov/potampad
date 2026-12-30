#!/bin/sh
# The calling workflow supplies trusted protected-environment inputs.
set -eu
mode=$1
case "$mode" in verify|promote) ;; *) exit 2 ;; esac
: "${VERSION:?}" "${BACKEND:?}" "${FRONTEND:?}" "${DIGEST:?}" "${RUN_ID:?}" "${ACCEPTANCE_JSON:?}"
if [ "$mode" = promote ]; then : "${APPROVED_ACCEPTANCE_SHA256:?}"; fi
export RELEASE_MODE="$mode"
IMAGE=ghcr.io/alekseylobanov/potampad
REPO=AlekseyLobanov/potampad
work=$(mktemp -d)
container=
trap 'if [ -n "$container" ]; then docker rm "$container" >/dev/null || true; fi; rm -rf "$work"' EXIT
# Validate before using any input in a path or remote request.
python3 - <<'PY'
import os,re
e=os.environ
assert re.fullmatch(r"[1-9][0-9]*",e["RUN_ID"])
assert re.fullmatch(r"[a-f0-9]{40}",e["BACKEND"])
assert re.fullmatch(r"[a-f0-9]{40}",e["FRONTEND"])
assert re.fullmatch(r"sha256:[a-f0-9]{64}",e["DIGEST"])
assert re.fullmatch(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)",e["VERSION"])

PY
gh api "repos/$REPO/actions/runs/$RUN_ID" > "$work/run.json"
attempt=$(python3 - "$work/run.json" <<'PY'
import json,sys
attempt=json.load(open(sys.argv[1]))["run_attempt"]
assert type(attempt) is int and attempt > 0
print(attempt)
PY
)
gh run download "$RUN_ID" --repo "$REPO" --name "candidate-$RUN_ID-$attempt" --dir "$work"
PYTHONPATH=scripts python3 - "$work" <<'PY'
import os,sys,json,datetime,hashlib
from pathlib import Path
from release_policy import validate_candidate,validate_run,validate_acceptance
e=os.environ; directory=Path(sys.argv[1])
candidate=json.loads((directory/"candidate.json").read_text())
run=json.loads((directory/"run.json").read_text())
validate_run(run,int(e["RUN_ID"]),e["BACKEND"],e["VERSION"])
validate_candidate(candidate,e["VERSION"],e["BACKEND"],e["FRONTEND"],e["DIGEST"],int(e["RUN_ID"]),run["run_attempt"])
checksum=validate_acceptance(e["ACCEPTANCE_JSON"],candidate,run,datetime.datetime.now(datetime.timezone.utc),e["APPROVED_ACCEPTANCE_SHA256"] if e["RELEASE_MODE"]=="promote" else None)
sbom=(directory/"sbom.cdx.json").read_bytes()
assert hashlib.sha256(sbom).hexdigest()==candidate["sbom_sha256"]
assert json.loads(sbom)["bomFormat"]=="CycloneDX"
(directory/"acceptance.sha256").write_text(checksum)
PY
test "$(gh api "repos/$REPO/contents/VERSION?ref=$BACKEND" -H 'Accept: application/vnd.github.raw+json')" = "$VERSION"
test "$(gh api "repos/$REPO/contents/frontend.lock?ref=$BACKEND" -H 'Accept: application/vnd.github.raw+json')" = "$FRONTEND"
# The first GHCR package is private by default. The owner must make it public
# before public acceptance/promotion can proceed, with explicit authorization.
test "$(python3 scripts/registry_manifest.py "$DIGEST" --anonymous)" = "$DIGEST"
printf '%s' "$GH_TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
branch=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["head_branch"])' "$work/run.json")
gh attestation verify "oci://$IMAGE@$DIGEST" --repo "$REPO" \
    --signer-workflow "$REPO/.github/workflows/candidate.yml" \
    --source-ref "refs/heads/$branch" --source-digest "$BACKEND" --signer-digest "$BACKEND" --deny-self-hosted-runners
rc=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["rc_number"])' "$work/candidate.json")
registry_digest() {
    docker buildx imagetools inspect "$1" > "$work/inspect" || return 1
    awk '/^Digest:/{print $2; exit}' "$work/inspect"
}
test "$(registry_digest "$IMAGE:$VERSION-rc.$rc")" = "$DIGEST"
# Extract the exact executable from the accepted platform image.
container=$(docker create --platform linux/amd64 --network none --read-only "$IMAGE@$DIGEST" version --json)
docker cp "$container:/potampad" "$work/potampad-linux-amd64"
test -x "$work/potampad-linux-amd64"
LC_ALL=C readelf -h "$work/potampad-linux-amd64" > "$work/elf-header"
grep -Eq 'Class:[[:space:]]+ELF64$' "$work/elf-header"
grep -Eq 'Machine:[[:space:]]+Advanced Micro Devices X86-64$' "$work/elf-header"
docker start -a "$container" > "$work/binary-version.json"
docker rm "$container" >/dev/null
container=
python3 -c 'import json,os,sys; assert json.load(sys.stdin)=={"version":os.environ["VERSION"],"backend_commit":os.environ["BACKEND"],"frontend_commit":os.environ["FRONTEND"]}' < "$work/binary-version.json"
printf 'Verified candidate %s@%s, backend %s, frontend %s, run %s\n' "$IMAGE" "$DIGEST" "$BACKEND" "$FRONTEND" "$RUN_ID"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '### Candidate and acceptance decision\n\n`%s@%s`\n\nBackend `%s`, frontend `%s`, workflow run %s attempt %s.\n\nAcceptance SHA256 `%s`.\n' "$IMAGE" "$DIGEST" "$BACKEND" "$FRONTEND" "$RUN_ID" "$attempt" "$(cat "$work/acceptance.sha256")" >> "$GITHUB_STEP_SUMMARY"
fi
if [ "$mode" = verify ]; then exit 0; fi
# The protected environment and common concurrency group cover all writes.
tag="v$VERSION"
assets='digest.txt potampad-linux-amd64'
python3 - "$work" <<'PY'
import os,sys,json,re
from pathlib import Path
e=os.environ; directory=Path(sys.argv[1])
candidate=json.loads((directory/"candidate.json").read_text())
fields={key:e[key] for key in ("RELEASE_NOTES","MIGRATION_NOTES","ROLLBACK_NOTES","VERSION","BACKEND","FRONTEND")}
fields.update(IMAGE=candidate["image"],DIGEST=candidate["digest"],
              RUN_ID=str(candidate["workflow_run"]),ATTEMPT=str(candidate["workflow_attempt"]))
template=Path("scripts/next-release.md.tmpl").read_text()
notes=re.sub(r"\{\{([A-Z_]+)\}\}",lambda match:fields[match[1]],template)
(directory/"release-notes.md").write_text(notes.rstrip("\n")+"\n")
(directory/"digest.txt").write_text(candidate["digest"]+"\n")
PY
git ls-remote --tags "https://github.com/$REPO.git" "refs/tags/$tag" > "$work/git-tag"
existing_git=$(cut -f1 "$work/git-tag")
existing_digest=$(python3 scripts/registry_manifest.py "$VERSION" --allow-missing)
PYTHONPATH=scripts python3 - "$existing_git" "$existing_digest" <<'PY'
import os,sys
from release_policy import verify_existing
verify_existing(sys.argv[1] or None,sys.argv[2] or None,os.environ["BACKEND"],os.environ["DIGEST"])
PY
release_exists=false
draft=false
gh api --paginate "repos/$REPO/releases?per_page=100" --jq '.[]' > "$work/releases"
python3 - "$work/releases" "$tag" > "$work/release" <<'PY'
import json,sys
matches=[item for line in open(sys.argv[1]) if (item:=json.loads(line))["tag_name"]==sys.argv[2]]
assert len(matches)<=1
if matches: print(json.dumps(matches[0]))
PY
if [ -s "$work/release" ]; then
    release_exists=true
    draft=$(python3 -c 'import json,sys; print(str(json.load(open(sys.argv[1]))["draft"]).lower())' "$work/release")
    mkdir "$work/published"
    python3 - "$work" $assets <<'PYNOTES'
import json,sys
from pathlib import Path
work=Path(sys.argv[1]); release=json.loads((work/"release").read_text())
assert (release.get("body") or "").rstrip("\n")== (work/"release-notes.md").read_text().rstrip("\n")
assert not release.get("prerelease")
names=[asset["name"] for asset in release["assets"]]
assert len(names)==len(set(names)) and set(names)<=set(sys.argv[2:])
PYNOTES
    # Check every existing asset. A partial draft may be finished only with the
    # identical candidate; a completed release must have all expected assets.
    for asset in $assets; do
        if python3 -c 'import json,sys; assert any(a["name"]==sys.argv[2] for a in json.load(open(sys.argv[1]))["assets"])' "$work/release" "$asset"; then
            gh release download "$tag" --repo "$REPO" --pattern "$asset" --dir "$work/published"
            cmp "$work/$asset" "$work/published/$asset"
        elif [ "$draft" = false ] || [ -z "$existing_git" ] || [ -z "$existing_digest" ]; then
            exit 1
        fi
    done
fi
# Verify ref creation before assigning the public stable image tag.
if [ -z "$existing_git" ]; then
    gh api "repos/$REPO/git/refs" -f ref="refs/tags/$tag" -f sha="$BACKEND" >/dev/null
fi
git ls-remote --tags "https://github.com/$REPO.git" "refs/tags/$tag" > "$work/confirmed-git"
test "$(cut -f1 "$work/confirmed-git")" = "$BACKEND"
if [ -z "$existing_digest" ]; then
    docker buildx imagetools create --prefer-index=false --tag "$IMAGE:$VERSION" "$IMAGE@$DIGEST"
fi
test "$(registry_digest "$IMAGE:$VERSION")" = "$DIGEST"
# Select the newest stable using all protected stable Git tags, not date order.
git ls-remote --tags "https://github.com/$REPO.git" > "$work/tags"
latest=$(PYTHONPATH=scripts python3 - "$work/tags" <<'PY'
import os,sys
from release_policy import newest
tags=[line.split()[1].removeprefix("refs/tags/") for line in open(sys.argv[1])]
print("true" if newest(os.environ["VERSION"],tags) else "false")
PY
)
if [ "$release_exists" = false ]; then
    gh release create "$tag" --repo "$REPO" --verify-tag --draft --title "PotamPad v$VERSION" --notes-file "$work/release-notes.md"
    draft=true
    mkdir "$work/published"
fi
if [ "$draft" = true ]; then
    for asset in $assets; do
        if [ ! -f "$work/published/$asset" ]; then
            gh release upload "$tag" "$work/$asset" --repo "$REPO"
            gh release download "$tag" --repo "$REPO" --pattern "$asset" --dir "$work/published"
            cmp "$work/$asset" "$work/published/$asset"
        fi
    done
    gh release edit "$tag" --repo "$REPO" --draft=false --latest="$latest"
fi
if [ "$latest" = true ]; then
    docker buildx imagetools create --prefer-index=false --tag "$IMAGE:latest" "$IMAGE@$DIGEST"
    test "$(registry_digest "$IMAGE:latest")" = "$DIGEST"
fi
test "$(registry_digest "$IMAGE:$VERSION")" = "$DIGEST"
test "$(registry_digest "$IMAGE:$VERSION-rc.$rc")" = "$DIGEST"
