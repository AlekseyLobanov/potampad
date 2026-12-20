# ADR 0007 · Canonical edit storage

Store each accepted batch's canonical changes in its `room_events` row.
`edit_batches` stores the receipt, request fingerprint, statistics and
revision lookup keys. The primary key `(room_id, event_seq)` also identifies
the journal row. The same transaction appends the journal event, inserts
the receipt and advances the document head.

WebSocket, SSE, sync and export continue to read the ordered journal. The
history query already joins the journal to the batch index. Rebase uses
the same join to load canonical changes in revision order. Participant
projection and the wire format stay the same.

Migration 00007 compares the legacy copy with the journal before removing
the duplicate column. A mismatch aborts the migration. Downgrading to
00006 reconstructs the legacy column from the journal, including edits
accepted after the upgrade.

Back up the database and stop the backend before migrating. Use the new
binary to run the migration and start it after the migration completes.
Run the down migration before starting the previous binary if rolling back.
Removing the duplicate reduces new writes. Reclaiming existing file space
is a separate maintenance operation.
