# ADR 0010 · Portable export replay

## Context

History export derives portable UTF-16 changes from the canonical journal and
verifies that replay produces the final document at the selected event cut.
Rebuilding a UTF-8 string for every revision makes small edits to large documents
expensive. Portable inserts sliced from those strings can also keep every full
document allocation alive until the export is released.

Cloning inserts fixes retention but still rebuilds and scans every document.
Export needs both exact text replay and portable operations, so the count-only
analytics projection is insufficient.

## Decision

Use a request-local `changeset.Replay` with one mutable UTF-16 buffer throughout
all export pages. Decode canonical changes with the existing CodeMirror decoder
and validate complete source coverage and surrogate boundaries before mutation.
Form portable changes directly from source section lengths and inserted text,
merging adjacent changed sections exactly as the previous text replay did.
Portable strings contain only inserted text and do not reference the document.

Apply a single length-changing section locally. For multiple such sections,
reserve the largest cumulative prefix growth, shift the source once and make a
forward pass. The reserved growth ensures the write position never overtakes
unread source, including alternating growth and deletion. This avoids quadratic
suffix shifts in fragmented revisions.

Materialize UTF-8 text once at the end through a builder, without a temporary
rune slice. Keep exact final text, revision and language comparisons. Retain the
existing consistent SQL snapshot, event sequence checks, roster projection,
archive reader and export JSON writer.

## Consequences

Equal-length replacements skip complete document copies; appends do not move the
existing suffix. State is proportional to the document's UTF-16 length. Edits at
the beginning still move the suffix in place, and the general worst-case work
per revision is proportional to source units, inserted units and section count.
The implementation is not a rope or a universal constant-time editor.

Export still collects the portable journal before writing JSON. Its memory grows
with the real exported history, and JSON decoding still allocates. The change
does not add pagination limits or truncate history. Actual journal input can
therefore dominate very large exports even after document replay is optimized.

No schema, protocol, dependencies, write admission or analytics changes are
required. Existing canonical history and compressed archives remain readable.
Regular tests compare exact portable operations and text with the previous
algorithm, exercise Unicode and fragmented edits, verify archived pages and
reject inconsistent final text/language and journal revision ranges.
