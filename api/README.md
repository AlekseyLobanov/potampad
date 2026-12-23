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
