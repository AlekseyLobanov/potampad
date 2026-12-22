-- +goose Up
-- Defer only while replacing the parent; validate every FK before clearing the
-- deferred DROP counter (SQLite counts references to the replaced table).
PRAGMA defer_foreign_keys=ON;
-- Preserve children with cascading deletes during the parent replacement.
CREATE TEMP TABLE classroom_keep_room_archive_blocks AS SELECT * FROM room_archive_blocks;
CREATE TEMP TABLE classroom_keep_room_archive_progress AS SELECT * FROM room_archive_progress;
CREATE TEMP TABLE classroom_keep_review_note_versions AS SELECT * FROM review_note_versions;
CREATE TEMP TABLE classroom_keep_review_intervals AS SELECT * FROM review_intervals;

CREATE TABLE rooms_rebuilt (
    id TEXT PRIMARY KEY NOT NULL, alias TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL CHECK (status IN ('open','closed')), reviewer_secret_hash BLOB NOT NULL,
    created_at TEXT NOT NULL, closed_at TEXT, closed_by TEXT, final_revision INTEGER, final_event_seq INTEGER,
    last_activity_at TEXT NOT NULL DEFAULT '1970-01-01T00:00:00Z',
    admission_locked BOOLEAN NOT NULL DEFAULT FALSE, review_seq BIGINT NOT NULL DEFAULT 0,
    interview_started_at TEXT,
    FOREIGN KEY(id,closed_by) REFERENCES participants(room_id,id),
    CHECK ((status = 'open' AND closed_at IS NULL AND closed_by IS NULL AND final_revision IS NULL AND final_event_seq IS NULL) OR
           (status = 'closed' AND closed_at IS NOT NULL AND final_revision IS NOT NULL AND final_event_seq IS NOT NULL))
);
INSERT INTO rooms_rebuilt SELECT id,alias,status,reviewer_secret_hash,created_at,closed_at,closed_by,final_revision,final_event_seq,last_activity_at,admission_locked,review_seq,interview_started_at FROM rooms;
DROP TABLE rooms;
ALTER TABLE rooms_rebuilt RENAME TO rooms;
INSERT INTO room_archive_blocks SELECT * FROM classroom_keep_room_archive_blocks;
DROP TABLE classroom_keep_room_archive_blocks;
INSERT INTO room_archive_progress SELECT * FROM classroom_keep_room_archive_progress;
DROP TABLE classroom_keep_room_archive_progress;
INSERT INTO review_note_versions SELECT * FROM classroom_keep_review_note_versions;
DROP TABLE classroom_keep_review_note_versions;
INSERT INTO review_intervals SELECT * FROM classroom_keep_review_intervals;
DROP TABLE classroom_keep_review_intervals;

CREATE INDEX rooms_expiry_candidates_idx ON rooms(status,last_activity_at,closed_at);
CREATE TEMP TABLE classroom_fk_guard (valid INTEGER CONSTRAINT classroom_foreign_keys_valid CHECK (valid=1));
INSERT INTO classroom_fk_guard SELECT 0 FROM pragma_foreign_key_check;
DROP TABLE classroom_fk_guard;
PRAGMA defer_foreign_keys=OFF;
CREATE TABLE api_tokens (
    id TEXT PRIMARY KEY NOT NULL, label TEXT NOT NULL, digest BLOB NOT NULL UNIQUE,
    created_at TEXT NOT NULL, last_used_at TEXT, expires_at TEXT, disabled_at TEXT
);
CREATE INDEX api_tokens_expiry_idx ON api_tokens(expires_at);
CREATE TABLE room_groups (
    id TEXT PRIMARY KEY NOT NULL, title TEXT NOT NULL, notes TEXT NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0), created_at TEXT NOT NULL,
    expires_at TEXT, files_frozen_at TEXT, deleting_at TEXT
);
CREATE INDEX room_groups_created_idx ON room_groups(created_at,id);
CREATE INDEX room_groups_expiry_idx ON room_groups(expires_at,id);
CREATE TABLE room_extensions (
    room_id TEXT PRIMARY KEY NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    group_id TEXT REFERENCES room_groups(id), title TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    begin_at TEXT, end_at TEXT, time_limit_ms BIGINT CHECK (time_limit_ms > 0 AND time_limit_ms <= 31536000000),
    deadline_at TEXT, max_users INTEGER CHECK (max_users > 0), profile_manifest TEXT,
    prelude TEXT NOT NULL DEFAULT '', postlude TEXT NOT NULL DEFAULT '', close_reason TEXT,
    CHECK ((begin_at IS NULL AND end_at IS NULL) OR (begin_at IS NOT NULL AND end_at IS NOT NULL AND begin_at < end_at))
);
CREATE INDEX room_extensions_group_idx ON room_extensions(group_id,room_id);
CREATE INDEX room_extensions_deadline_idx ON room_extensions(deadline_at,room_id);
CREATE TABLE room_admissions (
    room_id TEXT NOT NULL REFERENCES rooms(id) ON DELETE CASCADE, participant_id TEXT NOT NULL,
    admitted_at TEXT NOT NULL, revoked_at TEXT, PRIMARY KEY(room_id,participant_id),
    FOREIGN KEY(room_id,participant_id) REFERENCES participants(room_id,id)
);
CREATE INDEX room_admissions_active_idx ON room_admissions(room_id) WHERE revoked_at IS NULL;
CREATE TABLE file_blobs (
    sha256 BLOB PRIMARY KEY NOT NULL, codec TEXT NOT NULL CHECK (codec IN ('identity','gzip')),
    raw_size BIGINT NOT NULL CHECK (raw_size >= 0), stored_size BIGINT NOT NULL CHECK (stored_size >= 0), body BLOB NOT NULL
);
CREATE TABLE group_files (
    group_id TEXT NOT NULL REFERENCES room_groups(id) ON DELETE CASCADE,
    filename TEXT NOT NULL, digest BLOB NOT NULL REFERENCES file_blobs(sha256),
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0), PRIMARY KEY(group_id,filename)
);
CREATE INDEX group_files_digest_idx ON group_files(digest);
CREATE TABLE room_files (
    room_id TEXT NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    filename TEXT NOT NULL, digest BLOB NOT NULL REFERENCES file_blobs(sha256),
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0), PRIMARY KEY(room_id,filename)
);
CREATE INDEX room_files_digest_idx ON room_files(digest);
CREATE TABLE management_audit (
    id TEXT PRIMARY KEY NOT NULL, group_id TEXT REFERENCES room_groups(id) ON DELETE SET NULL,
    room_id TEXT REFERENCES rooms(id) ON DELETE SET NULL,
    actor_kind TEXT NOT NULL, actor_id TEXT, action TEXT NOT NULL, at TEXT NOT NULL,
    before_state TEXT, after_state TEXT
);
CREATE INDEX management_audit_room_idx ON management_audit(room_id,at,id);
CREATE INDEX management_audit_group_idx ON management_audit(group_id,at,id);
CREATE TABLE operations (
    id TEXT PRIMARY KEY NOT NULL, principal TEXT NOT NULL, request_id TEXT NOT NULL,
    request_digest BLOB NOT NULL, state TEXT NOT NULL CHECK (state IN ('pending','running','completed','failed')),
    created_at TEXT NOT NULL, finished_at TEXT, result TEXT,
    group_id TEXT REFERENCES room_groups(id) ON DELETE SET NULL,
    room_id TEXT REFERENCES rooms(id) ON DELETE SET NULL, UNIQUE(principal,request_id)
);
CREATE INDEX operations_cleanup_idx ON operations(finished_at,id);
CREATE TABLE operation_items (
    operation_id TEXT NOT NULL REFERENCES operations(id) ON DELETE CASCADE,
    room_id TEXT NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    status TEXT NOT NULL, code TEXT, version BIGINT, PRIMARY KEY(operation_id,room_id)
);
CREATE INDEX operation_items_room_idx ON operation_items(room_id,operation_id);

-- +goose Down
CREATE TEMP TABLE classroom_rollback_guard (empty INTEGER NOT NULL CONSTRAINT restore_classroom_backup_first CHECK (empty=1));
INSERT INTO classroom_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM api_tokens) OR EXISTS (SELECT 1 FROM room_groups) OR EXISTS (SELECT 1 FROM room_extensions) OR EXISTS (SELECT 1 FROM room_admissions) OR EXISTS (SELECT 1 FROM file_blobs) OR EXISTS (SELECT 1 FROM group_files) OR EXISTS (SELECT 1 FROM room_files) OR EXISTS (SELECT 1 FROM management_audit) OR EXISTS (SELECT 1 FROM operations) OR EXISTS (SELECT 1 FROM operation_items) OR EXISTS (SELECT 1 FROM rooms WHERE status='closed' AND closed_by IS NULL);
DROP TABLE classroom_rollback_guard;
DROP TABLE operation_items;
DROP TABLE operations;
DROP TABLE management_audit;
DROP TABLE room_files;
DROP TABLE group_files;
DROP TABLE file_blobs;
DROP TABLE room_admissions;
DROP TABLE room_extensions;
DROP TABLE room_groups;
DROP TABLE api_tokens;
-- Defer only while replacing the parent; validate every FK before clearing the
-- deferred DROP counter (SQLite counts references to the replaced table).
PRAGMA defer_foreign_keys=ON;
-- Preserve children with cascading deletes during the parent replacement.
CREATE TEMP TABLE classroom_keep_room_archive_blocks AS SELECT * FROM room_archive_blocks;
CREATE TEMP TABLE classroom_keep_room_archive_progress AS SELECT * FROM room_archive_progress;
CREATE TEMP TABLE classroom_keep_review_note_versions AS SELECT * FROM review_note_versions;
CREATE TEMP TABLE classroom_keep_review_intervals AS SELECT * FROM review_intervals;

CREATE TABLE rooms_rebuilt (
    id TEXT PRIMARY KEY NOT NULL, alias TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL CHECK (status IN ('open','closed')), reviewer_secret_hash BLOB NOT NULL,
    created_at TEXT NOT NULL, closed_at TEXT, closed_by TEXT, final_revision INTEGER, final_event_seq INTEGER,
    last_activity_at TEXT NOT NULL DEFAULT '1970-01-01T00:00:00Z',
    admission_locked BOOLEAN NOT NULL DEFAULT FALSE, review_seq BIGINT NOT NULL DEFAULT 0,
    interview_started_at TEXT,
    FOREIGN KEY(id,closed_by) REFERENCES participants(room_id,id),
    CHECK ((status = 'open' AND closed_at IS NULL AND closed_by IS NULL AND final_revision IS NULL AND final_event_seq IS NULL) OR
           (status = 'closed' AND closed_at IS NOT NULL AND closed_by IS NOT NULL AND final_revision IS NOT NULL AND final_event_seq IS NOT NULL))
);
INSERT INTO rooms_rebuilt SELECT id,alias,status,reviewer_secret_hash,created_at,closed_at,closed_by,final_revision,final_event_seq,last_activity_at,admission_locked,review_seq,interview_started_at FROM rooms;
DROP TABLE rooms;
ALTER TABLE rooms_rebuilt RENAME TO rooms;
INSERT INTO room_archive_blocks SELECT * FROM classroom_keep_room_archive_blocks;
DROP TABLE classroom_keep_room_archive_blocks;
INSERT INTO room_archive_progress SELECT * FROM classroom_keep_room_archive_progress;
DROP TABLE classroom_keep_room_archive_progress;
INSERT INTO review_note_versions SELECT * FROM classroom_keep_review_note_versions;
DROP TABLE classroom_keep_review_note_versions;
INSERT INTO review_intervals SELECT * FROM classroom_keep_review_intervals;
DROP TABLE classroom_keep_review_intervals;

CREATE INDEX rooms_expiry_candidates_idx ON rooms(status,last_activity_at,closed_at);
CREATE TEMP TABLE classroom_fk_guard (valid INTEGER CONSTRAINT classroom_foreign_keys_valid CHECK (valid=1));
INSERT INTO classroom_fk_guard SELECT 0 FROM pragma_foreign_key_check;
DROP TABLE classroom_fk_guard;
PRAGMA defer_foreign_keys=OFF;
