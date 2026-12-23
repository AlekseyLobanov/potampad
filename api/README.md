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
