-- +goose Up
ALTER TABLE clients ADD COLUMN context_signal_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE clients ADD COLUMN context_connection_at TIMESTAMPTZ;
CREATE TABLE review_intervals (
    room_id UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    id UUID NOT NULL,
    client_id UUID NOT NULL,
    participant_id UUID NOT NULL,
    display_name TEXT NOT NULL,
    kind TEXT NOT NULL,
    source TEXT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    started_at TIMESTAMPTZ,
    ended_at TIMESTAMPTZ,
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
