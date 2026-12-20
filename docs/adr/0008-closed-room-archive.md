# ADR 0008 · Closed-room archive

## Context

Closed rooms retain snapshots and the canonical edit journal for review, analytics,
sync and portable export. The archive keeps the original event sequence, batch
receipts and revision boundaries while reducing the bytes stored in closed rooms.

## Decision

Use independent installation options under `[archive]`. They are off by
default and work on both SQLite and PostgreSQL. `snapshots` packs stored snapshots
of closed rooms, `active_snapshots` compresses eligible snapshots as accepted
edits create them, and `events` packs closed-room event payloads.

Closed-room snapshots can replace their text with a zlib blob and its original
length. A versioned block can hold several complete canonical event payloads.
Event rows keep their keys and refer to a block by its first sequence. Persist
block and references within one transaction. Batch receipts retain their original
format and scope. Reads restore the payload before existing projection and replay.
Keep other event types and overly large individual edit payloads inline.

Archive work is resumable and limited by the configured number of transactions per
sweep. Each transaction handles at most one snapshot and one event block. The room
write lock serializes archive steps, restore and purge. PostgreSQL uses the room
row lock and SQLite uses its write transaction. Reads use the existing consistent
transaction. The background sweep only processes closed rooms. With `active_snapshots` enabled,
snapshot compression runs inside the existing edit transaction. When disabled,
that transaction still uses the original plain-text insert. Both writers use
`snapshot_min_bytes` and `min_savings_percent`. Readers select the
representation from the snapshot row and validate the original length.

Use `potampad archive compact` for an explicit pass over existing closed rooms with
the enabled formats. The background worker uses the same operations. A completed
room is considered processed for that format. Changing the block size or threshold
applies to work still pending for that format. Use a legacy restore before
re-encoding completed rooms.

## Deployment and rollback

Use the maintenance window to stop admitting traffic, let existing queries
finish and stop all backend instances. PostgreSQL's ordinary `DROP INDEX` in
00009 waits for locks held by active transactions, including history exports.
Finish any external queries against `room_events` before migrating.

With all archive flags off, run `potampad migrate up` and `potampad migrate check`
using the new binary. The resulting schema includes 00008 and 00009. Start all
backend instances with the new binary, then verify `/readyz`. Readiness requires the
latest schema, so it is checked after migration. Once all readers are ready, enable
the selected archive options and verify readiness again before resuming traffic.

Disabling archive writes keeps the new binary compatible with both representations.
Before returning to an older binary, stop archive writers and run
`potampad archive restore` with `snapshots`, `active_snapshots`, and `events` disabled. Restore locates
compressed snapshots in open rooms as well as closed-room archive records.
It can run on schema 00008 after later migrations have been rolled back. The migration down
refuses to remove archive support while archived payloads remain. Run
`potampad migrate down 7` after the restore and then start the old binary. Recheck
the last accepted revision and portable export after returning to the legacy
format.

Allocated pages can outlive removed payloads until the database reuses or
reclaims that space. Measure both the stored payload and physical database size.
Plan database maintenance separately from archive sweeps.
