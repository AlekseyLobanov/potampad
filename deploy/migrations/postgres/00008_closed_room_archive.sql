-- +goose Up
CREATE TABLE room_archive_blocks (
    room_id UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    first_seq BIGINT NOT NULL CHECK (first_seq > 0),
    last_seq BIGINT NOT NULL CHECK (last_seq >= first_seq),
    base_revision BIGINT NOT NULL CHECK (base_revision >= 0),
    last_revision BIGINT NOT NULL CHECK (last_revision > base_revision),
    raw_size INTEGER NOT NULL CHECK (raw_size BETWEEN 1 AND 262144),
    content BYTEA NOT NULL,
    PRIMARY KEY (room_id, first_seq)
);
CREATE INDEX room_archive_blocks_revision_idx ON room_archive_blocks(room_id, base_revision);
CREATE TABLE room_archive_progress (
    room_id UUID PRIMARY KEY NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    event_cursor BIGINT NOT NULL DEFAULT 0,
    snapshot_cursor BIGINT NOT NULL DEFAULT -1,
    events_done BOOLEAN NOT NULL DEFAULT FALSE,
    snapshots_done BOOLEAN NOT NULL DEFAULT FALSE
);
ALTER TABLE room_events ADD COLUMN archive_first BIGINT;
ALTER TABLE snapshots ADD COLUMN archived_size INTEGER;
ALTER TABLE snapshots ADD COLUMN archived_content BYTEA;

-- +goose Down
-- Serialize the guard with archive writers holding a row lock on rooms.
LOCK TABLE rooms IN ACCESS EXCLUSIVE MODE;
-- A rollback must restore the original payloads first.
CREATE TEMP TABLE archive_rollback_guard (empty INTEGER NOT NULL CONSTRAINT restore_closed_room_archive_first CHECK (empty = 1));
INSERT INTO archive_rollback_guard
SELECT CASE WHEN EXISTS (SELECT 1 FROM room_events WHERE archive_first IS NOT NULL)
              OR EXISTS (SELECT 1 FROM snapshots WHERE archived_size IS NOT NULL OR archived_content IS NOT NULL)
              OR EXISTS (SELECT 1 FROM room_archive_blocks)
            THEN 0 ELSE 1 END;
DROP TABLE archive_rollback_guard;
ALTER TABLE snapshots DROP COLUMN archived_content;
ALTER TABLE snapshots DROP COLUMN archived_size;
ALTER TABLE room_events DROP COLUMN archive_first;
DROP TABLE room_archive_progress;
DROP TABLE room_archive_blocks;
