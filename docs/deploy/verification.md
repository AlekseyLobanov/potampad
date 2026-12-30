# Verify a PotamPad release

Use the GitHub Release manifest and the image digest, rather than a mutable tag.

```sh
gh release download v0.5.0 --repo AlekseyLobanov/potampad
gh attestation verify oci://ghcr.io/alekseylobanov/potampad@sha256:<digest> \
  --repo AlekseyLobanov/potampad \
  --signer-workflow AlekseyLobanov/potampad/.github/workflows/candidate.yml \
  --source-ref refs/heads/master --source-digest <backend-sha>
docker run --rm ghcr.io/alekseylobanov/potampad@sha256:<digest> version --json
```

Replace the example version, digest and backend SHA with the values from the
approved Release. Compare the manifest, Git tag commit, both full revisions,
platform and version with the container. Inspect the attached CycloneDX SBOM.
The candidate OCI index contains BuildKit SBOM and provenance attestations.
Use the supplied Compose file and [upgrade procedure](upgrade.md).

## Maintainer workflow

A Release PR selects VERSION and frontend.lock and describes the public
changes, migration and rollback. Review and merge it before running
`Public candidate` on protected master (or a protected `release/X.Y` branch for an older patch line). Select a new RC number each time.
The candidate workflow builds once, records the OCI index digest, scans the
image and attests provenance. Run full acceptance against that digest.

Dispatch `Promote public candidate` with the accepted version, revisions,
digest, candidate run ID, UTC acceptance time and reviewed public notes.
Confirm the verification job's summary before approving the protected
publication environment. The promotion job repeats identity checks and only
assigns tags to the verified digest. Exact version conflicts block publication.
Acceptance older than seven days or preceding candidate completion expires.

Before enabling `POTAMPAD_PUBLIC_RELEASE_ENABLED`, configure protected master and any allowed hotfix branches,
required reviewers and protected-branch restrictions on both environments
(`public-candidate` and `public-release`), protected Git release tags, package
write permissions and immutable GitHub Releases. Review workflow changes
through protected branch rules. If the sole maintainer must approve their own
manual dispatch, configure environment review explicitly to permit that
workflow; otherwise nominate a separate reviewer. Verify that only authorized
maintainers can trigger or approve the jobs and that registry exact version
tags cannot be overwritten outside the serialized workflow. Verify the
environment API checks and the hosted runner's supported GitHub CLI version
before enabling. Enable `POTAMPAD_GHCR_BOOTSTRAP` only for an authorized first-package
creation; normal candidate runs require an existing registry repository.
Release approval is recorded in the protected environment.

GitHub Actions concurrency serializes active candidate/promotion jobs with
cancellation of running jobs disabled. GitHub may replace a queued run with
a newer queued run; dispatch the replaced candidate again with a fresh RC
number if required.
