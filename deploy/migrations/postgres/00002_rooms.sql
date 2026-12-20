-- +goose Up
ALTER TABLE rooms ADD COLUMN last_activity_at TIMESTAMPTZ NOT NULL DEFAULT '1970-01-01T00:00:00Z';
UPDATE rooms SET last_activity_at=created_at;
CREATE INDEX rooms_expiry_candidates_idx ON rooms(status,last_activity_at,closed_at);

CREATE TABLE reserved_aliases (
    alias TEXT PRIMARY KEY NOT NULL
);
INSERT INTO reserved_aliases(alias) SELECT alias FROM rooms;

CREATE TABLE reviewer_grants (
    room_id UUID NOT NULL REFERENCES rooms(id),
    secret_hash BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (room_id,secret_hash)
);
INSERT INTO reviewer_grants(room_id,secret_hash,created_at)
SELECT id,reviewer_secret_hash,created_at FROM rooms;

CREATE TABLE admin_settings (
    id INTEGER PRIMARY KEY CHECK (id=1),
    version BIGINT NOT NULL CHECK (version>=0),
    overrides JSONB NOT NULL
);
INSERT INTO admin_settings(id,version,overrides) VALUES(1,0,'{}');

CREATE TABLE history_groups (
    room_id UUID NOT NULL REFERENCES rooms(id),
    first_revision BIGINT NOT NULL CHECK (first_revision>0),
    last_revision BIGINT NOT NULL CHECK (last_revision>=first_revision),
    participant_id UUID NOT NULL,
    client_id UUID NOT NULL,
    group_type TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    last_edit_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ,
    end_reason TEXT,
    added_chars BIGINT NOT NULL CHECK (added_chars>=0),
    deleted_chars BIGINT NOT NULL CHECK (deleted_chars>=0),
    op_count BIGINT NOT NULL CHECK (op_count>0),
    PRIMARY KEY (room_id,first_revision),
    FOREIGN KEY (room_id,participant_id) REFERENCES participants(room_id,id),
    FOREIGN KEY (room_id,client_id) REFERENCES clients(room_id,id),
    CHECK ((ended_at IS NULL AND end_reason IS NULL) OR (ended_at IS NOT NULL AND end_reason IS NOT NULL))
);
CREATE UNIQUE INDEX history_groups_one_open_idx ON history_groups(room_id) WHERE ended_at IS NULL;

ALTER TABLE edit_batches ADD COLUMN original_base_revision BIGINT NOT NULL DEFAULT 0
    CHECK (original_base_revision >= 0 AND original_base_revision <= base_revision);
UPDATE edit_batches SET original_base_revision=base_revision;

-- +goose Down
ALTER TABLE edit_batches DROP COLUMN original_base_revision;
DROP TABLE history_groups;
DROP TABLE admin_settings;
DROP TABLE reviewer_grants;
DROP TABLE reserved_aliases;
DROP INDEX rooms_expiry_candidates_idx;
ALTER TABLE rooms DROP COLUMN last_activity_at;
