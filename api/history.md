# Portable history files

The reviewer and management history export operations, the standalone Classroom
history artifact and each room's `history.json` in a Classroom ZIP use the same
portable format. Authorization and snapshot rules are those of the corresponding
API. See [OpenAPI](openapi.json), the [archive layout](downloads.md), and the
[JSON Schema](history.schema.json). The schema is generated from OpenAPI with
`python3 scripts/history_schema.py` and supports both versioned layouts.

## Versions

Current writers emit `format: "potampad-history"`, `format_version: 2`,
`position_encoding: "utf-16"` and `line_ending: "LF"`. The document is UTF-8
JSON. See [v2 example](examples/history.json) and [v1 example](examples/history-v1.json).
Portable v1 files remain readable. A v1 reader may reject v2 files and must
be upgraded. See [ADR 0022](../docs/adr/0022-portable-history-v2.md).

The format includes no edit session secrets or private coding exercise blocks.
A history can contain deleted code, execution output, participant names, and
all versions of notes. Share it as private data.

`room.created_at` is the recorded creation time. `room.started_at` is the
recorded interview start, or null if unknown or not started. `room.closed_at`
is the recorded closing time, or null before closure. `exported_at` records the
snapshot time, shared by all rooms of a group export. No inferred date replaces
an unknown original date. Timestamps are RFC 3339 and the UI presents these
in the reader's local time zone.

The `cut` identifies the latest room event, document revision, room status
and (v2) review sequence. A closed room can gain note versions even when its
event and revision boundaries stay fixed. `review` is always present in v2.
Its `notes` list contains the latest versions at that cut, `note_changes`
contains versions after creation, and `note_versions` contains every saved
version in review sequence order, with the original author/editor metadata,
anchor and record time. Intervals retain unknown start/end times as null. Early v1 exports omitted the
context `client_id`; newer v1 and v2 exports carry it.
The historical roster contains participants associated with room events at
the cut. Note authors without a room event remain identifiable from the review
records themselves.

## Independent replay

1. Start with `initial_document`, revision zero. Check the encoding and line
   ending conventions and require the event sequence to run continuously from
   one through `cut.through_event_seq`.
2. Process the events in sequence order. For `edit.accepted`, apply `updates`
   in array order. Each update advances exactly one revision. Each operation
   in `changes` is a replacement `[from, to)` expressed in UTF-16 code units
   of the document **before that update**. Operations are ordered ascending
   and non-overlapping. Verify ranges, avoid splitting surrogate pairs,
   preserve valid Unicode and LF, then apply replacements from right to left.
   Never index these positions by UTF-8 bytes or Unicode code points.
3. Apply `document.language_changed` to the current language. Use the roster's
   `initial_display_name` and process `participant.renamed` to resolve names
   at the event where they appear. Other events do not change document text.
   Redacted events retain their sequence and timestamp. Run start/finish
   entries link via `run_id`; they are historical data, never instructions to
   execute code.
4. Check the reconstructed revision, exact text and language against
   `final_document` and the cut. Display an error if replay disagrees. Review
   note and interval boundaries must not exceed the exported review or event
   cut; those records do not change the document. JSON Schema validates the
   structural format. These relational checks are necessary beyond schema
   validation.

## Summary

`participant_count` is the roster length. `revision_count` is the final
revision number (excluding revision zero). `event_count` is the full event
count. `execution_count` counts `execution.started` events and
`completed_execution_count` counts `execution.finished` with status
`completed`. Errors and stopped runs are visible in their event records.
`paste_count` counts logical updates marked `input_kind: "paste"` and reflects
client reports. `note_count` counts current notes. `event_span_ms` is the
nonnegative span between first and last events, zero for fewer than two.
`interview_duration_ms` is the nonnegative elapsed milliseconds between actual
start and closure, or null if either is unknown. A local reader can compute
these values from both versions of history; v1 files may lack recorded dates.

## Transfer and verification

Preserve the downloaded bytes. Direct export filenames contain the canonical
alias, UTC snapshot date and revision, with `-live` before `-history.json`
for an open room. Classroom ZIP member names remain stable.

When signing is enabled, the server includes a `signature` object at the end
of the JSON. Verification and replay consistency are independent. The signature
attests to the installation's issuance and integrity of the file, but cannot
establish a participant's real identity or keep content confidential. The
viewer works locally and never needs to regain access to the original room.

## Signature profile v1

A signed history is one valid UTF-8 JSON object with an exact final suffix,
shown here with placeholders for the key ID and signature.

```text
,"signature":{"alg":"Ed25519-SHA256","kid":"<kid>","value":"<value>"}}\n
```

The final `\n` represents a single LF byte. `kid` is the lowercase hex SHA-256
of the raw 32-byte Ed25519 public key. `value` is the standard RFC 4648 padded
Base64 encoding of a 64-byte Ed25519 signature. No key is supplied by the file.
The installation's offline public-key set maps key IDs to standard padded
Base64 raw public keys.

Let `B` be the original complete object byte sequence before the signature was
attached, including its closing brace and excluding the final LF. Recover `B`
by matching the fixed suffix above, replacing it with `}` and preserving all
preceding bytes. Require valid UTF-8, strict JSON with no duplicate object
keys and a supported shape. For early signed v1 prototype files, a reader may accept a missing final LF.
The production v2 profile requires the final LF and the 64-character derived
key ID. No other trailing bytes or extra signature fields are part
of the profile.

Compute `D = SHA-256(UTF8("potampad-history/v1/" + kid + "\n") || B)` and
verify the Ed25519 signature on the 32 raw digest bytes using the trusted key
selected by `kid`. The signing profile is version 1 independently of the
history format version. The algorithm name is specific to PotamPad and is not
Ed25519ph. The browser uses Web Crypto `Ed25519` for the verification operation.
JSON parsing and reserialization must never reconstruct the signed bytes.
Changes to the byte representation, including reformatting, invalidate a
signature. A missing signature is unsigned and an unknown `kid` is untrusted.

For key provisioning and rotation see [operations](../docs/operations.md#history-signing).
