-- +goose Up
CREATE TABLE rooms (
    id UUID PRIMARY KEY NOT NULL,
    alias TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL CHECK (status IN ('open','closed')),
    reviewer_secret_hash BYTEA NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    closed_at TIMESTAMPTZ, closed_by UUID, final_revision BIGINT, final_event_seq BIGINT,
    CHECK ((status = 'open' AND closed_at IS NULL AND closed_by IS NULL AND final_revision IS NULL AND final_event_seq IS NULL) OR
           (status = 'closed' AND closed_at IS NOT NULL AND closed_by IS NOT NULL AND final_revision IS NOT NULL AND final_event_seq IS NOT NULL))
);
CREATE TABLE room_settings (
    room_id UUID PRIMARY KEY NOT NULL REFERENCES rooms(id),
    schema_version INTEGER NOT NULL, policy_id TEXT NOT NULL,
    policy_json JSONB NOT NULL, created_at TIMESTAMPTZ NOT NULL
);
CREATE TABLE participants (
    id UUID PRIMARY KEY NOT NULL, room_id UUID NOT NULL REFERENCES rooms(id),
    role TEXT NOT NULL CHECK (role IN ('participant','reviewer')),
    initial_display_name TEXT NOT NULL, display_name TEXT NOT NULL, joined_at TIMESTAMPTZ NOT NULL,
    UNIQUE(room_id,id)
);
ALTER TABLE rooms ADD CONSTRAINT rooms_closed_by_fk FOREIGN KEY(id,closed_by) REFERENCES participants(room_id,id);
CREATE TABLE sessions (
    id UUID PRIMARY KEY NOT NULL, room_id UUID NOT NULL, participant_id UUID NOT NULL,
    token_hash BYTEA NOT NULL UNIQUE, created_at TIMESTAMPTZ NOT NULL, expires_at TIMESTAMPTZ NOT NULL, revoked_at TIMESTAMPTZ,
    FOREIGN KEY(room_id,participant_id) REFERENCES participants(room_id,id)
);
CREATE TABLE clients (
    id UUID PRIMARY KEY NOT NULL, room_id UUID NOT NULL, participant_id UUID NOT NULL,
    initial_revision BIGINT NOT NULL CHECK (initial_revision >= 0), initial_event_seq BIGINT NOT NULL CHECK (initial_event_seq >= 0),
    created_at TIMESTAMPTZ NOT NULL, UNIQUE(room_id,id),
    FOREIGN KEY(room_id,participant_id) REFERENCES participants(room_id,id)
);
CREATE TABLE document_heads (
    room_id UUID PRIMARY KEY NOT NULL REFERENCES rooms(id),
    revision BIGINT NOT NULL CHECK (revision >= 0), event_seq BIGINT NOT NULL CHECK (event_seq >= 0),
    content TEXT NOT NULL, language TEXT NOT NULL, length_utf16 INTEGER NOT NULL CHECK (length_utf16 >= 0),
    char_count INTEGER NOT NULL CHECK (char_count >= 0), size_bytes INTEGER NOT NULL CHECK (size_bytes >= 0), line_count INTEGER NOT NULL CHECK (line_count >= 1)
);
CREATE TABLE room_events (
    room_id UUID NOT NULL REFERENCES rooms(id), seq BIGINT NOT NULL CHECK (seq > 0),
    event_type TEXT NOT NULL, participant_id UUID, actor_role_at_event TEXT CHECK (actor_role_at_event IN ('participant','reviewer')),
    recorded_at TIMESTAMPTZ NOT NULL, payload JSONB NOT NULL,
    PRIMARY KEY(room_id,seq), FOREIGN KEY(room_id,participant_id) REFERENCES participants(room_id,id)
);
CREATE TABLE edit_batches (
    room_id UUID NOT NULL, event_seq BIGINT NOT NULL, client_id UUID NOT NULL, batch_id UUID NOT NULL,
    base_revision BIGINT NOT NULL CHECK (base_revision >= 0), last_revision BIGINT NOT NULL CHECK (last_revision > base_revision),
    updates JSONB NOT NULL, request_fingerprint BYTEA NOT NULL,
    added_chars INTEGER NOT NULL CHECK (added_chars >= 0), deleted_chars INTEGER NOT NULL CHECK (deleted_chars >= 0),
    resulting_char_count INTEGER NOT NULL CHECK (resulting_char_count >= 0), resulting_size_bytes INTEGER NOT NULL CHECK (resulting_size_bytes >= 0),
    PRIMARY KEY(room_id,event_seq), UNIQUE(room_id,client_id,batch_id), UNIQUE(room_id,base_revision), UNIQUE(room_id,last_revision),
    FOREIGN KEY(room_id,event_seq) REFERENCES room_events(room_id,seq), FOREIGN KEY(room_id,client_id) REFERENCES clients(room_id,id)
);
CREATE TABLE snapshots (
    room_id UUID NOT NULL REFERENCES rooms(id), revision BIGINT NOT NULL CHECK (revision >= 0),
    content TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL, PRIMARY KEY(room_id,revision)
);
CREATE INDEX sessions_expiry_idx ON sessions(expires_at);
CREATE INDEX room_events_time_idx ON room_events(room_id,recorded_at,seq);
-- +goose Down
DROP TABLE snapshots;
DROP TABLE edit_batches;
DROP TABLE room_events;
DROP TABLE document_heads;
DROP TABLE clients;
DROP TABLE sessions;
ALTER TABLE rooms DROP CONSTRAINT rooms_closed_by_fk;
DROP TABLE participants;
DROP TABLE room_settings;
DROP TABLE rooms;
