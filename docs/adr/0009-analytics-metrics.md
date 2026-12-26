# ADR 0015 · Count-only history replay

## Context

Review analytics needs per-revision code-point counts, event metadata and input
hints. The original history fact reader derives counts by reconstructing the
entire UTF-8 document and scanning both old and new strings for each revision.
Small edits to a large document therefore cause allocations proportional to
revision count times document size. Moving the character counter between edits
reduces scans but retains those document allocations.

## Decision

Use a request-local `changeset.Metrics` instance for history fact replay. It
represents each UTF-16 unit by one byte: one for a code point's first unit, zero
for a trailing surrogate. The representation retains source length and surrogate
boundaries without retaining document content. Decode changes through the same
CodeMirror validator as text replay and validate every source section boundary
before changing state. Skip unchanged sections, count removed code points from
their unit weights, and add weights for inserted text. Carry character counts
between revisions and the metrics instance between archive pages. With multiple
length-changing sections, reserve the maximum prefix growth once and transform
retained spans in one forward pass, so unread source units are not overwritten
and fragmented deletions do not repeatedly shift the suffix.

Preserve the current event cut, snapshot lookup, per-revision metadata and archive
reader. Snapshot reconstruction up to the start of the selected range still uses
the existing text replay. Actual revision text, structural diff, editing and
export continue to use their existing text paths.

Find the first substantive edit from nonnegative batch addition/deletion totals:
all revisions in a canonical batch share its recorded timestamp. Keep revision
ordering and the event cut when selecting this row. Store only scalar values in
the rapid-input window and compact its active entries to reuse capacity.

## Consequences

Equal-length replacements skip full-document copies. State memory is proportional
to the document's UTF-16 length. A single length-changing section moves its suffix
in place; multiple such sections use the linear pass. Worst-case CPU per revision
is proportional to source units, inserted units and section count; this is not a
rope or a universal constant-time editor.
JSON decoding and per-revision fact arrays still allocate per request.

No schema, protocol, analytics thresholds or dependency changes are required.
Existing history and archived events work without a backfill. Tests compare
counts and metadata against text replay, including surrogate boundaries, invalid
changes, partial batches, event cuts and archive page boundaries. Persisting
per-revision metrics could avoid decoding changes during reads but would require
separate decisions about schema migration, historical backfill and archive/export
compatibility. It is not part of this change.
