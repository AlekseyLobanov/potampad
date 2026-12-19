-- +goose Up
CREATE TABLE rooms (
    id TEXT PRIMARY KEY NOT NULL,
    alias TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL CHECK (status IN ('open','closed')),
    reviewer_secret_hash BLOB NOT NULL,
    created_at TEXT NOT NULL,
    closed_at TEXT, closed_by TEXT, final_revision INTEGER, final_event_seq INTEGER,
    FOREIGN KEY(id,closed_by) REFERENCES participants(room_id,id),
    CHECK ((status = 'open' AND closed_at IS NULL AND closed_by IS NULL AND final_revision IS NULL AND final_event_seq IS NULL) OR
           (status = 'closed' AND closed_at IS NOT NULL AND closed_by IS NOT NULL AND final_revision IS NOT NULL AND final_event_seq IS NOT NULL))
);
CREATE TABLE room_settings (
    room_id TEXT PRIMARY KEY NOT NULL REFERENCES rooms(id),
    schema_version INTEGER NOT NULL, policy_id TEXT NOT NULL,
    policy_json TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE TABLE participants (
    id TEXT PRIMARY KEY NOT NULL, room_id TEXT NOT NULL REFERENCES rooms(id),
    role TEXT NOT NULL CHECK (role IN ('participant','reviewer')),
    initial_display_name TEXT NOT NULL, display_name TEXT NOT NULL, joined_at TEXT NOT NULL,
    UNIQUE(room_id,id)
);
CREATE TABLE sessions (
    id TEXT PRIMARY KEY NOT NULL, room_id TEXT NOT NULL, participant_id TEXT NOT NULL,
    token_hash BLOB NOT NULL UNIQUE, created_at TEXT NOT NULL, expires_at TEXT NOT NULL, revoked_at TEXT,
    FOREIGN KEY(room_id,participant_id) REFERENCES participants(room_id,id)
);
CREATE TABLE clients (
    id TEXT PRIMARY KEY NOT NULL, room_id TEXT NOT NULL, participant_id TEXT NOT NULL,
    initial_revision INTEGER NOT NULL CHECK (initial_revision >= 0), initial_event_seq INTEGER NOT NULL CHECK (initial_event_seq >= 0),
    created_at TEXT NOT NULL, UNIQUE(room_id,id),
    FOREIGN KEY(room_id,participant_id) REFERENCES participants(room_id,id)
);
CREATE TABLE document_heads (
    room_id TEXT PRIMARY KEY NOT NULL REFERENCES rooms(id),
    revision INTEGER NOT NULL CHECK (revision >= 0), event_seq INTEGER NOT NULL CHECK (event_seq >= 0),
    content TEXT NOT NULL, language TEXT NOT NULL, length_utf16 INTEGER NOT NULL CHECK (length_utf16 >= 0),
    char_count INTEGER NOT NULL CHECK (char_count >= 0), size_bytes INTEGER NOT NULL CHECK (size_bytes >= 0), line_count INTEGER NOT NULL CHECK (line_count >= 1)
);
CREATE TABLE room_events (
    room_id TEXT NOT NULL REFERENCES rooms(id), seq INTEGER NOT NULL CHECK (seq > 0),
    event_type TEXT NOT NULL, participant_id TEXT, actor_role_at_event TEXT CHECK (actor_role_at_event IN ('participant','reviewer')),
    recorded_at TEXT NOT NULL, payload TEXT NOT NULL,
    PRIMARY KEY(room_id,seq), FOREIGN KEY(room_id,participant_id) REFERENCES participants(room_id,id)
);
CREATE TABLE edit_batches (
    room_id TEXT NOT NULL, event_seq INTEGER NOT NULL, client_id TEXT NOT NULL, batch_id TEXT NOT NULL,
    base_revision INTEGER NOT NULL CHECK (base_revision >= 0), last_revision INTEGER NOT NULL CHECK (last_revision > base_revision),
    updates TEXT NOT NULL, request_fingerprint BLOB NOT NULL,
    added_chars INTEGER NOT NULL CHECK (added_chars >= 0), deleted_chars INTEGER NOT NULL CHECK (deleted_chars >= 0),
    resulting_char_count INTEGER NOT NULL CHECK (resulting_char_count >= 0), resulting_size_bytes INTEGER NOT NULL CHECK (resulting_size_bytes >= 0),
    PRIMARY KEY(room_id,event_seq), UNIQUE(room_id,client_id,batch_id), UNIQUE(room_id,base_revision), UNIQUE(room_id,last_revision),
    FOREIGN KEY(room_id,event_seq) REFERENCES room_events(room_id,seq), FOREIGN KEY(room_id,client_id) REFERENCES clients(room_id,id)
);
CREATE TABLE snapshots (
    room_id TEXT NOT NULL REFERENCES rooms(id), revision INTEGER NOT NULL CHECK (revision >= 0),
    content TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY(room_id,revision)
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
UPDATE rooms SET status='open', closed_at=NULL, closed_by=NULL, final_revision=NULL, final_event_seq=NULL;
DROP TABLE participants;
DROP TABLE room_settings;
DROP TABLE rooms;
