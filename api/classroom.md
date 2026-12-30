# Classroom API

Paths below are relative to `/api/v1`. See the [API overview](README.md),
[management examples](examples/management.json), [classroom examples](examples/classroom.json)
and [download formats](downloads.md).

## Files

Management clients list files with `GET /manage/{groups|rooms}/{id}/files`.
Use `PUT`, `GET` or `DELETE` on the corresponding `/files/{filename}` path for
individual files. Authorized participants and reviewers use
`GET /rooms/{alias}/files` and `GET /rooms/{alias}/files/{filename}`.

Lists describe the original bytes with `name`, `size_bytes`, `sha256` and
`version`. Management also receives `scope`. Replacement and deletion require
a quoted `If-Match`. Missing or stale preconditions return 412. Upload original
`application/octet-stream` bytes without Content-Encoding. The limits are
32 effective files, 50 MiB original and 10 MiB stored per file, and 100 MiB
original per room. Reads are private and use no-store. First participant
admission or room closure freezes bindings.

## Runtime profiles

The server lists verified `runtime_profiles` in capabilities. Go has
`profile_id: null`. Public references identify immutable manifests at
`/runtime/manifests/<sha256>.json`. Current aliases use no-store.
Assigned Python profiles retain their original manifest identity across builds.
Availability exposes only the eligible public reference before joining and
the saved preload policy. Bootstrap may add `execution.runtime`. Private
teaching blocks and file metadata stay outside bootstrap.

Authorized `GET /rooms/{alias}/execution/preparation` returns only `runtime`,
`prelude` and `postlude`. Protocol 3 requires the prepared `manifest_digest`
for run permission. Protocol 2 checks a supplied digest and retains compatibility
when omitted. Missing or corrupt artifacts return 409 `runtime_unavailable`.
The server does not silently substitute a different profile.

## Time windows

A management room PATCH uses `expected_version` and optional `begin_at`,
`end_at` and `time_limit_ms`. Omission preserves a value. Null clears the
restriction. The reply contains `title`, `notes` and `version`. Read the
managed room again for updated deadlines. Reviewer metadata PATCH excludes
time fields. Adding time limits upgrades an ordinary room to protocol 3
without changing identity or first start. Rooms without classroom fields
retain their original protocol 1 or 2 negotiation.

## Group actions

Send `POST /manage/groups/{id}/actions` with a UUID `Idempotency-Key`.
Choose close, extend with positive `delta_ms`, or window with nullable begin
and end values. A 202 response includes `operation_id`. Poll
`GET /manage/operations/{id}` for counters and an ID-ordered result page.
The `limit` range is 1–100 with a default of 50.

The operation uses a snapshot of the rooms. Inspect individual outcomes for
skipped rooms, missing limits and version conflicts. Accepted jobs survive
restart. Revoking API authority stops remaining work. Accepted global
administrator jobs survive logout and token rotation while administrator
authority remains configured. Receipts expire 24 hours after completion.

## Retention and deletion

Ending a room preserves its data. Grouped rooms follow the group's retention
date in every state. A null date keeps them indefinitely. Ordinary interviews
follow their own TTL.

| Request | Required input | Success |
| --- | --- | --- |
| `DELETE /manage/rooms/{id}` | Current management credentials, no body or idempotency key | 204 after commit, including a well-formed absent ID |
| `DELETE /manage/groups/{id}` | Management credentials, UUID `Idempotency-Key` and `{"confirm_id":"<same group UUID>"}` | Empty 202 on acceptance and matching retries |

An invalid room UUID yields 404 `resource_not_found`. A room in an expired or
deleting group yields 404 `room_not_found`. Removal erases private content,
admissions, audit data and personal file bindings. Alias reservations and
blobs referenced elsewhere survive.

Expired and deleting groups immediately deny access to their rooms. Cleanup
resumes after restart. Group deletion has no Location header or operation
ID. The operations endpoint polls group actions only. Deletion receipts
survive while pending and for 24 hours after physical cleanup. Retries do
not extend that period. Changing the body under the same principal, method,
path and key returns 409 `idempotency_conflict`.

## Creation retries

After authentication, a changed payload with the same key returns 409 before
the availability check. A matching replay for an expired or deleting group or
its rooms returns 404 `group_not_found` or `room_not_found`, even before
physical cleanup. Available resources retain the saved 201 response.
Rechecking availability leaves the receipt payload, deletion marker and
original expiry unchanged.

Physical cleanup replaces the stored creation payload with a data-free marker
until its original 24-hour boundary. Matching replay returns 404 and changed
payload returns 409. After expiry a new request follows normal alias validation
and reservation rules.
