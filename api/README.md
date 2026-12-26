# API contract starter

`openapi.json` records all 26 agreed `/api/v1` routes. Their planned role is in
`x-planned-access`. Only capabilities works; all room endpoints return 501.
Before M1, add real request/response schemas, security schemes and error types.
The synchronization protocol is not implemented. WebSocket/SSE routes do not
upgrade or stream yet. The public backend must never expose reviewer-only data
through a participant route; stub handlers have no access to domain data.

Classroom files use separate `GET /manage/{groups|rooms}/{id}/files` lists and
`PUT|GET|DELETE .../files/{filename}` byte routes. Participants and reviewers use
`GET /rooms/{alias}/files` and `GET .../files/{filename}` after current room
authorization. Lists return original-byte `name,size_bytes,sha256,version`;
management also includes `scope`. A quoted `If-Match` is required for replacement
and deletion (412 on absent/stale precondition). PUT accepts only original
`application/octet-stream` bytes, with no Content-Encoding. Limits are 32 effective
files, 50 MiB original/10 MiB stored per file and 100 MiB original per room. Reads are
private and no-store; first participant admission or close freezes bindings.

Capabilities publish verified available `runtime_profiles` including Go with
`profile_id:null`. Public runtime references identify an immutable manifest at
`/runtime/manifests/<sha256>.json`; current aliases are no-store. Assigned Python
profiles retain the original manifest and assets across builds. Availability
exposes only the eligible before-join public reference and snapshot preload
policy. Typed bootstrap may add `execution.runtime`; private blocks and file
metadata never enter bootstrap. Authorized `GET /rooms/{alias}/execution/preparation`
returns only `{runtime,prelude,postlude}`. Protocol 3 run permission requires the
prepared `manifest_digest`; supplied protocol 2 digests are also checked. Missing
or corrupt exact artifacts return 409 `runtime_unavailable`, with no silent
profile substitution. Ordinary protocol 2 omission retains legacy compatibility.

Management temporal PATCH uses `expected_version`, optional `begin_at`, `end_at`
and `time_limit_ms`; omission preserves a value and null removes a restriction.
The reply remains `{title,notes,version}`. Reread the managed room for deadlines.
Reviewer metadata PATCH does not accept temporal fields. Adding temporal limits
upgrades an ordinary room to protocol3 without resetting identity or first start;
ordinary rooms without classroom fields retain their v1/v2 negotiation.

`POST /manage/groups/{id}/actions` accepts close, extend with positive `delta_ms`,
or window with nullable begin/end, using a UUID Idempotency-Key. It returns202
`{operation_id}`. GET `/manage/operations/{id}` supplies whole-operation counters
and an ID-ordered page (`limit`1..100, default50). A snapshot excludes later rooms;
closed/deleted/no-limit skips and version conflicts are individual outcomes.
Accepted jobs survive restart; revoked API authority stops remaining items.
Accepted global admin jobs survive logout/rotation, and require configured admin
authority to remain enabled. Receipt retention is24h after terminal completion.

Individual managed room deletion uses `DELETE /api/v1/manage/rooms/{id}` with current management credentials and no body or idempotency key. It returns 204 after commit, including for a well-formed absent ID. Malformed path UUIDs return 404 resource_not_found; a room whose parent is expired/deleting returns 404 room_not_found. Removal erases private content, admissions, audit and personal file bindings, preserving neighboring shared blobs and the alias reservation. Creation receipts become data-free tombstones until their original 24-hour boundary: matching authenticated creation replay returns 404, changed payload returns 409. After expiry fresh creation is allowed subject to normal alias validation/reservation.

Group deletion: `DELETE /api/v1/manage/groups/{id}` requires a UUID `Idempotency-Key` and JSON `{"confirm_id":"<same group UUID>"}`. An authenticated accepted request and each matching retry return an **empty 202** with no Location or operation ID; this confirms acceptance only. Expired/deleting groups and their rooms deny access immediately, and cleanup resumes after restart. Group deletion receipts are retained while pending, then for 24 hours after physical cleanup; retries do not extend that window. Changed body under the same principal/method/path/key returns409 idempotency_conflict. The operations GET endpoint only reads group actions and does not poll deletions.

Grouped rooms in every status use the group's optional retention date; a null date retains them indefinitely despite their room policy TTL. Ordinary interviews retain their existing TTL. End Room preserves data. Group expiry/deletion removes private work, audit and file bindings, preserving alias reservations and blobs still referenced by other rooms/groups.

Cached creation responses also respect current group availability. After normal authentication and canonical-payload comparison, same-key group or grouped-room creation replay returns404 (`group_not_found` or `room_not_found`) while that group is expired or deleting, even before physical cleanup. Changed body still returns409 idempotency_conflict first. Available resources preserve the saved successful201 JSON values and leave the stored receipt payload unchanged. This check neither reruns creation nor changes the stored payload/gone marker/original receipt expiry; physical cleanup performs the data-free tombstone transition.

### Consistent classroom downloads

Management authentication applies to `GET /api/v1/manage/groups/{id}/artifacts.zip`
and `GET /api/v1/manage/rooms/{id}/artifacts/{kind}`. Room/reviewer sessions do not
provide management authority. The API bearer and current admin cookie/session/config
are checked again after staging, as are current resource/parent-group availability.
Deleted, deleting or expired groups cannot start delivery. Downloads do not change
admission, clocks, history, closure or retention. Individual requests capture their
own cuts; use the group ZIP when all rooms must share one database snapshot.

Every success has `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`, exact
`Content-Length`, quoted attachment filename, `X-PotamPad-As-Of` (UTC RFC3339) and
`X-PotamPad-Is-Final: true|false`. Individual downloads also include decimal
`X-PotamPad-Event-Seq`, `X-PotamPad-Review-Seq`, `X-PotamPad-Revision` and
`X-PotamPad-Metadata-Version`. Finality comes from durable closed state at the cut.
An open or empty group still returns a complete ZIP with `is_final=false`; no rooms
are omitted. A group is final only when nonempty and every snapshot room is closed.

ZIP MIME is `application/zip`, filename `potampad-group-<UUID>.zip`. Individual
filename is `potampad-room-<UUID>-<basename>`. Kinds `history`, `metadata` and
`environment` use those basenames plus `.json`, MIME `application/json`.
`initial` and `final` use the language at revision0 and at cut respectively,
MIME `text/plain; charset=utf-8` even for JSON source. Extensions match editor
downloads: txt/py/go/js/ts/java/cpp/sql/json/md, unknown language→txt.
`prelude`, `postlude`, `solution` use `.py` and the same text MIME; on non-Python
cuts they return409 `artifact_unavailable`. Empty Python blocks are empty files.

The ZIP contains root `manifest.json`, `group.json`, `summary.csv`, `README.txt`,
shared `datasets/<name>` once, then `rooms/<immutable UUID>/metadata.json`,
`history.json`, `environment.json`, `initial.<ext>`, `final.<ext>`, personal
`datasets/<name>` and Python-only `prelude.py`, `postlude.py`, `solution.py`.
Logical filenames/bindings are retained even when storage deduplicates identical
raw content. Paths never use user-entered room titles. Manifest format is
`potampad-classroom`, format_version1, with group_id/as_of/is_final,
counters total/scheduled/waiting/running/closed, ordered rooms containing status,
finality, through_event_seq/through_review_seq/revision/metadata_version,
artifact paths and effective dataset references `{name,scope,path}`. Its sorted
`members` list records `{path,size_bytes,sha256}` for exact uncompressed bytes of
every member except manifest itself. Runtime manifest identity digest has its own
published definition and is distinct from this raw member SHA.

Room metadata is the safe management room projection plus as_of/is_final and
both sequence boundaries. History remains unchanged `potampad-history` v1 and
portable replay, excluding private blocks/datasets and credentials. Environment
contains language/profile_id/manifest_digest/python_version/pyodide_version,
packages, assigned_manifest (the exact saved manifest string) and ordered runs
`{run_id,revision,language,manifest_digest}`. Unknown legacy values are null;
no runs is `[]`. Versions/packages come from the assigned Python manifest, never
an updated current build. Recorded runs preserve their actual stored digest even
if that build's assets are unavailable. No old Go binaries/runtime wheels or uv
environment are archived. Environment is informational, without CPython/OS
compatibility or reproducibility promises.

CSV header is exactly:

```text
room_id,alias,title,notes,status,is_final,created_at,first_join_at,last_edit_at,deadline_at,closed_at,close_reason,participant_count,active_seats,revision,revision_count,run_count,size_bytes,duration_ms,through_event_seq,through_review_seq,metadata_version,as_of
```

CSV uses UTF-8/LF, standard quoting, empty fields for nulls, UTC timestamps and
decimal integers. Revision_count counts logical revisions after revision0, so
it equals revision. Duration is null without a first join; otherwise start→close
or start→as_of. Formula-significant string cells are prefixed with an apostrophe,
including after Unicode whitespace/control; JSON retains exact original strings.
No-show revision0 may contain nonempty initial text. Open final/solution files use
the confirmed current text and retain null closed_at/close_reason.

`solution.py` reads all three adjacent source files before executing; captures
compile/exec/globals; independently compiles prelude.py, final.py (diagnostic
main.py), postlude.py using dont_inherit=True and shared globals; stops at first
error. Forming/verifying an archive never executes student code. README explains
mapping effective datasets to `/data/<name>` with cwd `/data`. Extraction does not
mount/install/run anything or reproduce browser sandbox/network/time/output rules.

One process-wide injected staging slot covers ZIP and individual artifacts from
allocation through delivery/cleanup. Busy→503 `archive_busy`, `Retry-After: 1`.
Complete temporary file limit is2 GiB including ZIP headers/central directory;
overflow→413 `archive_too_large`; temporary-space failure→507
`archive_storage_unavailable`. Unknown kind→404 `artifact_not_found`; unavailable
group/room uses existing404 codes. No success header/byte is sent before full
staging and current authority checks. There is no resume/range/cache contract.
Cancellation and shutdown remove owned0600 temporary files; startup removes owned
abandoned files. Staging failure disables the capability while existing-room
flows continue; direct downloads return their canonical error. An interrupted
response terminates without an error JSON suffix. Do not retry by interpreting a
prior group list as the archive's finality or cut.

Administrative settings validation uses HTTP 400 and the existing
`invalid_request` code. `error.details.issues` contains objects with `field`
(the editable dotted key), `message` and `hint`. Clients should preserve the
draft and display these next to fields and in a linked summary. No submitted
values or credentials are included in issues. The editable
`context_tracking_enabled` boolean applies only to newly created rooms;
`null` inherits the server configuration like other settings overrides.
