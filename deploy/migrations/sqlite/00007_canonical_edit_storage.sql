-- +goose Up
-- Keep the duplicate until every batch has matching journal data.
CREATE TEMP TABLE canonical_edit_storage_guard (
    valid INTEGER CONSTRAINT matching_edit_updates CHECK (valid = 1)
);
INSERT INTO canonical_edit_storage_guard(valid)
SELECT 0 WHERE EXISTS (
    SELECT 1 FROM edit_batches b
    LEFT JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
    WHERE e.event_type IS NOT 'edit.accepted'
       OR json_type(b.updates) IS NOT 'array'
       OR (e.payload->'updates') IS NOT json(b.updates)
);
DROP TABLE canonical_edit_storage_guard;
ALTER TABLE edit_batches DROP COLUMN updates;

-- +goose Down
CREATE TABLE edit_batches_with_updates (
    room_id TEXT NOT NULL, event_seq INTEGER NOT NULL, client_id TEXT NOT NULL, batch_id TEXT NOT NULL,
    base_revision INTEGER NOT NULL CHECK (base_revision >= 0), last_revision INTEGER NOT NULL CHECK (last_revision > base_revision),
    updates TEXT NOT NULL, request_fingerprint BLOB NOT NULL,
    added_chars INTEGER NOT NULL CHECK (added_chars >= 0), deleted_chars INTEGER NOT NULL CHECK (deleted_chars >= 0),
    resulting_char_count INTEGER NOT NULL CHECK (resulting_char_count >= 0), resulting_size_bytes INTEGER NOT NULL CHECK (resulting_size_bytes >= 0),
    original_base_revision INTEGER NOT NULL DEFAULT 0 CHECK (original_base_revision >= 0 AND original_base_revision <= base_revision),
    PRIMARY KEY(room_id,event_seq), UNIQUE(room_id,client_id,batch_id), UNIQUE(room_id,base_revision), UNIQUE(room_id,last_revision),
    FOREIGN KEY(room_id,event_seq) REFERENCES room_events(room_id,seq), FOREIGN KEY(room_id,client_id) REFERENCES clients(room_id,id)
);
INSERT INTO edit_batches_with_updates(
    room_id,event_seq,client_id,batch_id,base_revision,last_revision,updates,request_fingerprint,
    added_chars,deleted_chars,resulting_char_count,resulting_size_bytes,original_base_revision
)
SELECT b.room_id,b.event_seq,b.client_id,b.batch_id,b.base_revision,b.last_revision,
       CASE WHEN json_type(e.payload,'$.updates')='array' THEN e.payload->'updates' END,
       b.request_fingerprint,b.added_chars,b.deleted_chars,b.resulting_char_count,b.resulting_size_bytes,b.original_base_revision
FROM edit_batches b
LEFT JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq AND e.event_type='edit.accepted';
DROP TABLE edit_batches;
ALTER TABLE edit_batches_with_updates RENAME TO edit_batches;
