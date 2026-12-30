# Verify a PotamPad release

Use the [GitHub Release](https://github.com/AlekseyLobanov/potampad/releases)
for the version you intend to run. The server tag identifies the source pair
through `frontend.lock`. The image reference pins the OCI index by digest.
Download `compose.yaml` from the same Git tag.

## What to download

| File | v0.1.0 | Releases built with the current publication workflow |
| --- | --- | --- |
| `digest.txt` | Release asset | Release asset |
| `compose.yaml` | Release asset and Git tag | Git tag |
| `potampad-linux-amd64` | Inside the image as `/potampad` | Also a separate release asset |
| Candidate metadata and CycloneDX SBOM | [Manifest](https://github.com/AlekseyLobanov/potampad/releases/download/v0.1.0/release-manifest.json) and [SBOM](https://github.com/AlekseyLobanov/potampad/releases/download/v0.1.0/sbom.cdx.json) | Candidate workflow artifacts while retained |

The [first release](https://github.com/AlekseyLobanov/potampad/releases/tag/v0.1.0)
also includes `acceptance.json`. GitHub provides source archives separately.
Inspect the actual asset list for the version you select.

## Check the container

Install GitHub CLI and Docker. Authenticate to GitHub and GHCR with read-only
access for the attestation check. Run the following in a fresh directory.
The example targets Linux/amd64 and the v0.1.0 build from `master`. For a
maintenance release, set `branch` to the candidate workflow's actual source
branch, such as `release/0.1`. Confirm the branch and tag in the public run.

```sh
(
  set -eu
  repo=AlekseyLobanov/potampad
  tag=v0.1.0
  branch=master
  gh release download "$tag" --repo "$repo" --pattern digest.txt
  digest=$(cat digest.txt)
  printf '%s\n' "$digest" | grep -Exq 'sha256:[0-9a-f]{64}'
  image="ghcr.io/alekseylobanov/potampad@$digest"
  backend=$(gh api "repos/$repo/commits/$tag" --jq .sha)
  frontend=$(gh api "repos/$repo/contents/frontend.lock?ref=$backend" -H 'Accept: application/vnd.github.raw+json')
  printf 'Expected version %s\nServer %s\nWeb %s\n' "${tag#v}" "$backend" "$frontend"
  gh attestation verify "oci://$image" --repo "$repo" \
    --signer-workflow "$repo/.github/workflows/candidate.yml" \
    --source-ref "refs/heads/$branch" --source-digest "$backend" \
    --signer-digest "$backend" --deny-self-hosted-runners
  docker run --rm "$image" version --json
)
```

Compare `version`, `backend_commit` and `frontend_commit` with the three
expected values. On an existing installation use
`docker compose exec potampad /potampad version --json`. Stop on any mismatch.

## Check a standalone executable

For a release that lists `potampad-linux-amd64`, download the file from that
release. Compare the SHA-256 printed by `sha256sum potampad-linux-amd64` with
the digest for that **file** on GitHub. The digest in `digest.txt` identifies
the container index. For an independent comparison, extract `/potampad` from
the verified Linux/amd64 image and compare the bytes with `cmp`. Only then run
`chmod +x potampad-linux-amd64` and `./potampad-linux-amd64 version --json`
and compare the same three fields.

See [deployment](README.md), [upgrade and recovery](upgrade.md) and the
[maintainer workflow](maintainers.md).
