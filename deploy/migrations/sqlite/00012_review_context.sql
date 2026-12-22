-- +goose Up
ALTER TABLE clients ADD COLUMN context_signal_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE clients ADD COLUMN context_connection_at TEXT;
CREATE TABLE review_intervals (
    room_id TEXT NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    client_id TEXT NOT NULL,
    participant_id TEXT NOT NULL,
    display_name TEXT NOT NULL,
    kind TEXT NOT NULL,
    source TEXT NOT NULL,
    observed_at TEXT NOT NULL,
    started_at TEXT,
    ended_at TEXT,
    start_seq BIGINT,
    end_seq BIGINT,
    PRIMARY KEY (room_id, id)
);
CREATE UNIQUE INDEX review_intervals_open_idx ON review_intervals(room_id,client_id,kind) WHERE end_seq IS NULL;
CREATE INDEX review_intervals_pending_idx ON review_intervals(observed_at) WHERE start_seq IS NULL;

-- +goose Down
DROP TABLE review_intervals;
ALTER TABLE clients DROP COLUMN context_connection_at;
ALTER TABLE clients DROP COLUMN context_signal_seq;
