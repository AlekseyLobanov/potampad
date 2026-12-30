# Release workflow for maintainers

For installation and artifact checks, see [release verification](verification.md).

A Release PR selects VERSION and frontend.lock and describes the public
changes, migration and rollback. Review and merge it before running
`Public candidate` on master (or a `release/X.Y` branch for an older patch line). Select a new RC number each time.
The candidate workflow builds once, records the OCI index digest, scans the
image and attests provenance. Run full acceptance against that digest.

Dispatch `Promote public candidate` with the accepted version, revisions,
digest, candidate run ID, the exact compact public JSON acceptance decision,
and reviewed public notes. The public decision contains the version, RC number,
both source SHAs, image digest, candidate run ID and attempt, acceptance time,
PASS status, evidence checksum and assessment checksum. It contains no private
reports or workspace paths. The owner must validate the current decision and
set `POTAMPAD_ACCEPTANCE_SHA256` as a secret in the protected `public-release` environment
to the SHA256 of the UTF-8 JSON bytes passed to the workflow (no added newline).
Do not set a fallback repository or organization secret. Clear or replace the
value when acceptance is revoked or superseded. The read-only job verifies the
candidate and decision structure and displays the checksum. Compare it with
the approved decision when reviewing the run. The
promotion job repeats these checks and requires the owner-approved checksum
before any writes. Acceptance older than seven days, predating candidate
completion, or tied to a previous run attempt is rejected. Exact version
conflicts block publication.

## Release notes

Use the opening text to describe changes a user can observe, who benefits
and any limitations or exceptions in verification. In the migration section,
state whether the schema changed, what to back up and which steps require
downtime. State explicitly whether the previous binary can run against the
new schema. If compatibility is unknown, describe restoration from a verified
pre-upgrade backup. Keep the image reference and Compose link in the generated
portion of the release. Use the actual build's run and attempt for provenance.

## Repository setup

Before enabling `POTAMPAD_PUBLIC_RELEASE_ENABLED`, configure branch-name
restrictions on the environments (`master` and `release/*` for
`public-candidate`, `master` for `public-release`), package write permissions
and immutable GitHub Releases. Restrict workflow editing and dispatch to
trusted maintainers. Environment reviewers are optional if the owner elects
manual workflow dispatch without a second approval. The promotion job still
requires the current acceptance decision SHA256 from the release environment
secret. Verify that registry exact version tags cannot be overwritten outside
the serialized workflow. Verify the
environment API checks and the hosted runner's supported GitHub CLI version
before enabling. Enable `POTAMPAD_GHCR_BOOTSTRAP` only for an authorized first-package
creation. Normal candidate runs require an existing registry repository.
The first GHCR package is private by default. After an explicitly authorized
first push, the package owner must grant public visibility and verify anonymous
pull access before public acceptance and promotion. The bootstrap lookup fails
closed on authorization errors. If initial scoped lookup cannot establish that the package
is absent, use a separately authorized harmless seed in the target package,
then create the normal candidate. Verify first-package creation and token access
with the owner before enabling the workflows. Git tag creation may require
additional workflow-write permission for commits that modify GitHub workflow
files relative to the default branch. The built-in token cannot request that
permission. Resolve any denied ref creation with the owner before stable image
tagging, by creating the exact approved lightweight Git tag with separate authorization.
The promotion job checks existing tags and refuses a different SHA or digest.

## Publication and retries

A successful candidate records the SHA256 of the CycloneDX SBOM and its run
attempt. The complete OCI index, including BuildKit SBOM and provenance, is
copied byte-for-byte to the stable tag. Promotion extracts the executable from
the accepted Linux/amd64 image, checks its architecture and version identity,
and uploads it with `digest.txt`. The candidate metadata and SBOM remain in
the workflow artifacts. A partially completed promotion can be
retried with the identical current acceptance decision and public notes while
acceptance remains valid. Existing draft assets are compared and skipped,
missing assets uploaded and compared before publication. Unexpected assets,
conflicting assets or notes, or stale approval stop the retry for owner review. The workflow never
replaces an existing draft asset or changes a published release's notes.

Release approval is recorded in the protected environment secret and manual workflow dispatch.

GitHub Actions concurrency serializes active candidate/promotion jobs with
cancellation of running jobs disabled. GitHub may replace a queued run with
a newer queued run. Dispatch the replaced candidate again with a fresh RC
number if required.
