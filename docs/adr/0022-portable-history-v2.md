# ADR 0022 · Portable history v2

## Context

The published v1 history schema rejected additional root properties. The
writer already included `groups` and nullable `pending_group`, which the
schema omitted. New exports need actual room dates, review boundaries,
original note versions, summary statistics and an optional installation
signature. A strict v1 reader could reject these additions. Accepting them
under an unchanged format version would obscure the incompatibility.

## Decision

Correct the v1 schema to describe the fields already emitted. Preserve this
schema and an example for existing files. The portable viewer accepts v1 and
v2, but new history export responses and Classroom history artifacts use v2.
The change is a deliberate portable file format transition, including on
installations without signing keys. The HTTP API namespace, live edit
protocol, persisted journal and Classroom ZIP layout retain their versions.

Deployment requires upgrading the reader and writer together. External
consumers pinned to `format_version: 1` need to update before retrieving new
exports. They can still use the old reader on stored v1 files. No server
conversion or reconstruction of unknown dates or note metadata is required.

The v2 response pins all three sequence boundaries to one database snapshot.
It contains the complete stored review note journal only in the export DTO.
The network review-data response retains its existing schema and projection.
The export writer signs the final serialized bytes when signing is configured.

The OpenAPI 3.0 schemas are authoritative for the generated portable JSON
Schema. A deterministic generator projects references and OpenAPI nullable
properties to draft-07. Automated tests compare the generated schema to the
committed file and validate real exports and both versioned examples.

## Consequences

Portable replay remains independent of CodeMirror and unchanged across format
versions. New metadata extends the export's confidentiality boundary. A reader
must check replay and signature separately. A signature is optional for
unconfigured installations. Missing signatures cannot prove origin or integrity.
See the [portable format](../../api/history.md) for field and replay semantics.
