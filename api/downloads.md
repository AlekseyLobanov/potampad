# Classroom downloads

[API overview](README.md) · [Groups and files](classroom.md)

Use `GET /api/v1/manage/groups/{id}/artifacts.zip` for a consistent snapshot
of every room in a group. Use `GET /api/v1/manage/rooms/{id}/artifacts/{kind}`
for a single file. Separate requests can reflect different points in time.

Both endpoints require management credentials. A room or reviewer session
alone is insufficient. After preparing the file, the server rechecks API
bearer or administrator authorization and the status of the room and group.
Deleted, deleting and expired groups cannot start delivery. Downloads leave
admissions, clocks, history, closure and retention unchanged.

## Responses

Successful responses include `Cache-Control: no-store`, `X-Content-Type-Options:
nosniff`, the exact `Content-Length` and a quoted attachment filename.
`X-PotamPad-As-Of` gives the snapshot time in UTC RFC 3339.
`X-PotamPad-Is-Final` is `true` for a closed room or a nonempty group whose
rooms were all closed at that point. An open or empty group still returns a
complete archive with `is_final=false`.

Individual downloads include four decimal headers, `X-PotamPad-Event-Seq`,
`X-PotamPad-Review-Seq`, `X-PotamPad-Revision` and `X-PotamPad-Metadata-Version`.
Their filenames follow `potampad-room-<UUID>-<basename>`, except history
files that use the [alias, snapshot date and revision](history.md#transfer-and-verification)
filename shared with the direct history export. Members inside ZIPs keep the
canonical paths below.

| Kind | File | Content type |
| --- | --- | --- |
| `history`, `metadata`, `environment` | Kind followed by `.json` | `application/json` |
| `initial`, `final` | Source at revision 0 or the snapshot, with its language extension | `text/plain; charset=utf-8`, including JSON source |
| `prelude`, `postlude`, `solution` | Python source with a `.py` extension | `text/plain; charset=utf-8` |

Source extensions match editor downloads (`txt`, `py`, `go`, `js`, `ts`, `java`,
`cpp`, `sql`, `json` and `md`). Unknown languages use `txt`. Empty Python blocks
produce empty files. Requesting a Python-only file for another language
returns 409 `artifact_unavailable`.

## ZIP layout

The group response is `application/zip` with filename `potampad-group-<UUID>.zip`.

- The root contains `manifest.json`, `group.json`, `summary.csv` and `README.txt`.
  Each shared dataset appears once under `datasets/<name>`.
- Each `rooms/<UUID>/` contains `metadata.json`, `history.json`, `environment.json`,
  `initial.<ext>`, `final.<ext>` and any personal `datasets/<name>`. Python rooms
  also include `prelude.py`, `postlude.py` and `solution.py`.
- Paths use immutable room IDs. Storage deduplication preserves logical names
  and bindings in the archive.

The `potampad-classroom` manifest uses `format_version` 1. It includes
`group_id`, `as_of`, `is_final` and counts for total, scheduled, waiting, running
and closed rooms. Ordered room entries record status, finality,
`through_event_seq`, `through_review_seq`, `revision`, `metadata_version`,
artifact paths and effective dataset references with `name`, `scope` and `path`.
The sorted `members` list records `path`, `size_bytes` and `sha256` for the
uncompressed bytes of every file except the manifest itself. Runtime manifest
identity uses a separate digest definition. If installation signing is
configured, every `history.json` is signed after its `exported_at` has been
set to the manifest `as_of`. The listed hashes and sizes include those exact
signed bytes. The manifest also has a final `signature` member using the
[history signature profile](history.md#signature-profile-v1), with domain
`potampad-classroom/v1/`. Its format version stays 1 and the signature member is
optional. To verify the pack, validate the manifest's signature, reject duplicate
or unexpected paths and verify the size and SHA-256 of every member in the
complete inventory, excluding the manifest itself. ZIP metadata and compression
are independent of these checks. Each room history can be verified and opened on
its own with the history viewer.

Room metadata adds snapshot time, finality and both sequence boundaries to
the management view. The [potampad-history v2 file](history.md) supports portable replay
and excludes private teaching blocks, datasets and credentials. Other files
in the archive can contain private teaching materials.

The environment records language, profile ID, manifest digest, Python and
Pyodide versions, packages, the exact saved `assigned_manifest` string and
ordered runs with `run_id`, `revision`, `language` and `manifest_digest`.
Unknown legacy values are null. A room without runs has an empty list.
Python versions and packages describe the assigned manifest. Recorded runs
keep their original digests even when assets become unavailable. The archive
omits old Go binaries, runtime wheels and uv environments. It cannot guarantee
reproducibility on another operating system or interpreter.

## Summary CSV

The CSV uses this header.

```text
room_id,alias,title,notes,status,is_final,created_at,first_join_at,last_edit_at,deadline_at,closed_at,close_reason,participant_count,active_seats,revision,revision_count,run_count,size_bytes,duration_ms,through_event_seq,through_review_seq,metadata_version,as_of
```

The file uses UTF-8, LF line endings, standard quoting, empty fields for nulls,
UTC timestamps and decimal integers. `revision_count` excludes revision 0 and
equals `revision`. Duration runs from first join until closure or the snapshot
time. It is null before first join. Text that could be interpreted as a spreadsheet
formula gets a leading apostrophe, including after Unicode whitespace or control
characters. JSON preserves the original strings.

A room with no participants may still have initial text. For an open room,
final and solution files use the latest confirmed text at the snapshot.
`closed_at` and `close_reason` remain null.

## Python submissions

Creating or verifying an archive never executes student code. If you choose
to run `solution.py`, use an isolated environment appropriate for untrusted
code. It reads all three adjacent source files, captures `compile`, `exec` and
`globals`, then separately compiles `prelude.py`, `final.py` (reported as
`main.py`) and `postlude.py` with `dont_inherit=True`. Execution shares globals
and stops on the first error. The included README explains how to map datasets to
`/data/<name>` with `/data` as the working directory. Extraction alone does not
install packages, mount files or reproduce browser sandbox and resource limits.

## Limits and failure handling

One staging slot per process covers preparation through cleanup. A busy slot
returns 503 `archive_busy` with `Retry-After: 1`. The 2 GiB limit includes ZIP
headers and the central directory. Exceeding it returns 413 `archive_too_large`.
Insufficient temporary storage returns 507 `archive_storage_unavailable`.
An unknown kind returns 404 `artifact_not_found`. Unavailable rooms and groups
use the usual 404 codes.

The server completes staging and authorization before sending success headers.
Clients cannot rely on resuming, byte ranges or caching. A broken response ends
without a JSON error suffix. Discard incomplete files. Use the new download's
own snapshot time and finality when retrying.

Cancellation and shutdown remove the server's mode-0600 temporary files.
Startup removes abandoned files it owns. A staging failure can disable the
download capability while existing rooms remain usable.
