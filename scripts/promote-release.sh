#!/bin/sh
# The calling workflow supplies trusted protected-environment inputs.
set -eu
mode=$1
case "$mode" in verify|promote) ;; *) exit 2 ;; esac
: "${VERSION:?}" "${BACKEND:?}" "${FRONTEND:?}" "${DIGEST:?}" "${RUN_ID:?}" "${ACCEPTED_AT:?}"
IMAGE=ghcr.io/alekseylobanov/potampad
REPO=AlekseyLobanov/potampad
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Validate before using any input in a path or remote request.
python3 - <<'PY'
import os,re
from datetime import datetime
e=os.environ
assert re.fullmatch(r"[1-9][0-9]*",e["RUN_ID"])
assert re.fullmatch(r"[a-f0-9]{40}",e["BACKEND"])
assert re.fullmatch(r"[a-f0-9]{40}",e["FRONTEND"])
assert re.fullmatch(r"sha256:[a-f0-9]{64}",e["DIGEST"])
assert re.fullmatch(r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)",e["VERSION"])
datetime.fromisoformat(e["ACCEPTED_AT"].replace("Z","+00:00"))
PY
gh api "repos/$REPO/actions/runs/$RUN_ID" > "$work/run.json"
gh run download "$RUN_ID" --repo "$REPO" --name "candidate-$RUN_ID" --dir "$work"
PYTHONPATH=scripts python3 - "$work" <<'PY'
import os,sys,json,datetime
from pathlib import Path
from release_policy import validate_candidate,validate_run
e=os.environ; directory=Path(sys.argv[1])
candidate=json.loads((directory/"candidate.json").read_text())
run=json.loads((directory/"run.json").read_text())
validate_run(run,int(e["RUN_ID"]),e["BACKEND"])
assert datetime.datetime.fromisoformat(e["ACCEPTED_AT"].replace("Z","+00:00")) >= datetime.datetime.fromisoformat(run["updated_at"].replace("Z","+00:00"))
validate_candidate(candidate,e["VERSION"],e["BACKEND"],e["FRONTEND"],e["DIGEST"],int(e["RUN_ID"]),e["ACCEPTED_AT"],datetime.datetime.now(datetime.timezone.utc))
assert (directory/"sbom.cdx.json").is_file()
PY
test "$(gh api "repos/$REPO/contents/VERSION?ref=$BACKEND" -H 'Accept: application/vnd.github.raw+json')" = "$VERSION"
test "$(gh api "repos/$REPO/contents/frontend.lock?ref=$BACKEND" -H 'Accept: application/vnd.github.raw+json')" = "$FRONTEND"
gh attestation verify "oci://$IMAGE@$DIGEST" --repo "$REPO" \
    --signer-workflow "$REPO/.github/workflows/candidate.yml" \
    --source-ref refs/heads/master --source-digest "$BACKEND" --deny-self-hosted-runners
rc=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["rc_number"])' "$work/candidate.json")
registry_digest() {
    docker buildx imagetools inspect "$1" > "$work/inspect"
    awk '/^Digest:/{print $2; exit}' "$work/inspect"
}
test "$(registry_digest "$IMAGE:$VERSION-rc.$rc")" = "$DIGEST"
printf 'Verified candidate %s@%s, backend %s, frontend %s, run %s\n' "$IMAGE" "$DIGEST" "$BACKEND" "$FRONTEND" "$RUN_ID"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '### Accepted candidate\n\n`%s@%s`\n\nBackend `%s`, frontend `%s`, workflow run %s.\n' "$IMAGE" "$DIGEST" "$BACKEND" "$FRONTEND" "$RUN_ID" >> "$GITHUB_STEP_SUMMARY"
fi
if [ "$mode" = verify ]; then exit 0; fi
# The protected environment and common concurrency group cover all writes.
printf '%s' "$GH_TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
tag="v$VERSION"
gh api "repos/$REPO/contents/compose.yaml?ref=$BACKEND" -H 'Accept: application/vnd.github.raw+json' > "$work/compose.yaml"
python3 - "$work" <<'PY'
import os,sys,json
from pathlib import Path
e=os.environ; directory=Path(sys.argv[1])
candidate=json.loads((directory/"candidate.json").read_text())
data={key:candidate[key] for key in ("version","rc_number","backend_commit","frontend_commit","image","digest","workflow_run")}
data["platforms"]=["linux/amd64"]
data["migration_notes"]=e["MIGRATION_NOTES"]
data["rollback_notes"]=e["ROLLBACK_NOTES"]
(directory/"release-manifest.json").write_text(json.dumps(data,indent=2)+"\n")
(directory/"release-notes.md").write_text(e["RELEASE_NOTES"]+"\n\n## Migration\n\n"+e["MIGRATION_NOTES"]+"\n\n## Rollback\n\n"+e["ROLLBACK_NOTES"]+"\n\nImage: `"+data["image"]+"@"+data["digest"]+"`\n")
(directory/"digest.txt").write_text(data["digest"]+"\n")
PY
git ls-remote --tags "https://github.com/$REPO.git" "refs/tags/$tag" > "$work/git-tag"
existing_git=$(cut -f1 "$work/git-tag")
existing_digest=
if docker buildx imagetools inspect "$IMAGE:$VERSION" > "$work/stable" 2>&1; then
    existing_digest=$(awk '/^Digest:/{print $2; exit}' "$work/stable")
    test -n "$existing_digest"
else
    grep -Eiq 'manifest unknown|MANIFEST_UNKNOWN' "$work/stable"
fi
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
    # Check every existing asset. A partial draft may be finished only with the
    # identical candidate; a completed release must have all expected assets.
    for asset in release-manifest.json digest.txt sbom.cdx.json compose.yaml; do
        if python3 -c 'import json,sys; assert any(a["name"]==sys.argv[2] for a in json.load(open(sys.argv[1]))["assets"])' "$work/release" "$asset"; then
            gh release download "$tag" --repo "$REPO" --pattern "$asset" --dir "$work/published"
            cmp "$work/$asset" "$work/published/$asset"
        elif [ "$draft" = false ] || [ -z "$existing_git" ] || [ -z "$existing_digest" ]; then
            exit 1
        fi
    done
fi
# The candidate must be anonymously readable before it can become a public release.
mkdir "$work/anonymous"
docker --config "$work/anonymous" manifest inspect "$IMAGE@$DIGEST" >/dev/null
if [ -z "$existing_digest" ]; then
    docker buildx imagetools create --prefer-index=false --tag "$IMAGE:$VERSION" "$IMAGE@$DIGEST"
fi
test "$(registry_digest "$IMAGE:$VERSION")" = "$DIGEST"
if [ -z "$existing_git" ]; then
    gh api "repos/$REPO/git/refs" -f ref="refs/tags/$tag" -f sha="$BACKEND" >/dev/null
fi
git ls-remote --tags "https://github.com/$REPO.git" "refs/tags/$tag" > "$work/confirmed-git"
test "$(cut -f1 "$work/confirmed-git")" = "$BACKEND"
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
fi
if [ "$draft" = true ]; then
    gh release edit "$tag" --repo "$REPO" --notes-file "$work/release-notes.md"
    gh release upload "$tag" "$work/release-manifest.json" "$work/digest.txt" "$work/sbom.cdx.json" "$work/compose.yaml" --repo "$REPO" --clobber
    gh release edit "$tag" --repo "$REPO" --draft=false --latest="$latest"
fi
if [ "$latest" = true ]; then
    docker buildx imagetools create --prefer-index=false --tag "$IMAGE:latest" "$IMAGE@$DIGEST"
    test "$(registry_digest "$IMAGE:latest")" = "$DIGEST"
fi
test "$(registry_digest "$IMAGE:$VERSION")" = "$DIGEST"
test "$(registry_digest "$IMAGE:$VERSION-rc.$rc")" = "$DIGEST"
