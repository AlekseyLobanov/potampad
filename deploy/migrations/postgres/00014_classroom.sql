-- +goose Up
ALTER TABLE rooms DROP CONSTRAINT rooms_check;
ALTER TABLE rooms ADD CONSTRAINT rooms_check CHECK ((status = 'open' AND closed_at IS NULL AND closed_by IS NULL AND final_revision IS NULL AND final_event_seq IS NULL) OR
           (status = 'closed' AND closed_at IS NOT NULL AND final_revision IS NOT NULL AND final_event_seq IS NOT NULL));
CREATE TABLE api_tokens (
    id UUID PRIMARY KEY NOT NULL, label TEXT NOT NULL, digest BYTEA NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL, last_used_at TIMESTAMPTZ, expires_at TIMESTAMPTZ, disabled_at TIMESTAMPTZ
);
CREATE INDEX api_tokens_expiry_idx ON api_tokens(expires_at);
CREATE TABLE room_groups (
    id UUID PRIMARY KEY NOT NULL, title TEXT NOT NULL, notes TEXT NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0), created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ, files_frozen_at TIMESTAMPTZ, deleting_at TIMESTAMPTZ
);
CREATE INDEX room_groups_created_idx ON room_groups(created_at,id);
CREATE INDEX room_groups_expiry_idx ON room_groups(expires_at,id);
CREATE TABLE room_extensions (
    room_id UUID PRIMARY KEY NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    group_id UUID REFERENCES room_groups(id), title TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    begin_at TIMESTAMPTZ, end_at TIMESTAMPTZ, time_limit_ms BIGINT CHECK (time_limit_ms > 0 AND time_limit_ms <= 31536000000),
    deadline_at TIMESTAMPTZ, max_users INTEGER CHECK (max_users > 0), profile_manifest JSONB,
    prelude TEXT NOT NULL DEFAULT '', postlude TEXT NOT NULL DEFAULT '', close_reason TEXT,
    CHECK ((begin_at IS NULL AND end_at IS NULL) OR (begin_at IS NOT NULL AND end_at IS NOT NULL AND begin_at < end_at))
);
CREATE INDEX room_extensions_group_idx ON room_extensions(group_id,room_id);
CREATE INDEX room_extensions_deadline_idx ON room_extensions(deadline_at,room_id);
CREATE TABLE room_admissions (
    room_id UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE, participant_id UUID NOT NULL,
    admitted_at TIMESTAMPTZ NOT NULL, revoked_at TIMESTAMPTZ, PRIMARY KEY(room_id,participant_id),
    FOREIGN KEY(room_id,participant_id) REFERENCES participants(room_id,id)
);
CREATE INDEX room_admissions_active_idx ON room_admissions(room_id) WHERE revoked_at IS NULL;
CREATE TABLE file_blobs (
    sha256 BYTEA PRIMARY KEY NOT NULL, codec TEXT NOT NULL CHECK (codec IN ('identity','gzip')),
    raw_size BIGINT NOT NULL CHECK (raw_size >= 0), stored_size BIGINT NOT NULL CHECK (stored_size >= 0), body BYTEA NOT NULL
);
CREATE TABLE group_files (
    group_id UUID NOT NULL REFERENCES room_groups(id) ON DELETE CASCADE,
    filename TEXT NOT NULL, digest BYTEA NOT NULL REFERENCES file_blobs(sha256),
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0), PRIMARY KEY(group_id,filename)
);
CREATE INDEX group_files_digest_idx ON group_files(digest);
CREATE TABLE room_files (
    room_id UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    filename TEXT NOT NULL, digest BYTEA NOT NULL REFERENCES file_blobs(sha256),
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0), PRIMARY KEY(room_id,filename)
);
CREATE INDEX room_files_digest_idx ON room_files(digest);
CREATE TABLE management_audit (
    id UUID PRIMARY KEY NOT NULL, group_id UUID REFERENCES room_groups(id) ON DELETE SET NULL,
    room_id UUID REFERENCES rooms(id) ON DELETE SET NULL,
    actor_kind TEXT NOT NULL, actor_id TEXT, action TEXT NOT NULL, at TIMESTAMPTZ NOT NULL,
    before_state JSONB, after_state JSONB
);
CREATE INDEX management_audit_room_idx ON management_audit(room_id,at,id);
CREATE INDEX management_audit_group_idx ON management_audit(group_id,at,id);
CREATE TABLE operations (
    id UUID PRIMARY KEY NOT NULL, principal TEXT NOT NULL, request_id UUID NOT NULL,
    request_digest BYTEA NOT NULL, state TEXT NOT NULL CHECK (state IN ('pending','running','completed','failed')),
    created_at TIMESTAMPTZ NOT NULL, finished_at TIMESTAMPTZ, result JSONB,
    group_id UUID REFERENCES room_groups(id) ON DELETE SET NULL,
    room_id UUID REFERENCES rooms(id) ON DELETE SET NULL, UNIQUE(principal,request_id)
);
CREATE INDEX operations_cleanup_idx ON operations(finished_at,id);
CREATE TABLE operation_items (
    operation_id UUID NOT NULL REFERENCES operations(id) ON DELETE CASCADE,
    room_id UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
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
ALTER TABLE rooms DROP CONSTRAINT rooms_check;
ALTER TABLE rooms ADD CONSTRAINT rooms_check CHECK ((status = 'open' AND closed_at IS NULL AND closed_by IS NULL AND final_revision IS NULL AND final_event_seq IS NULL) OR
           (status = 'closed' AND closed_at IS NOT NULL AND closed_by IS NOT NULL AND final_revision IS NOT NULL AND final_event_seq IS NOT NULL));
