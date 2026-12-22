-- +goose Up
CREATE TABLE review_note_versions (
    room_id TEXT NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    note_id TEXT NOT NULL,
    version BIGINT NOT NULL,
    review_seq BIGINT NOT NULL,
    anchor_event_seq BIGINT NOT NULL,
    payload TEXT NOT NULL,
    PRIMARY KEY (room_id, note_id, version),
    UNIQUE (room_id, review_seq)
);

-- +goose Down
DROP TABLE review_note_versions;
