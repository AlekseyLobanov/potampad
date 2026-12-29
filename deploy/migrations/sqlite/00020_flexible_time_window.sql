-- +goose Up
CREATE TABLE room_extensions_new (
    room_id TEXT PRIMARY KEY NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    group_id TEXT REFERENCES room_groups(id), title TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '',
    begin_at TEXT, end_at TEXT, time_limit_ms BIGINT CHECK (time_limit_ms > 0 AND time_limit_ms <= 31536000000),
    deadline_at TEXT, max_users INTEGER CHECK (max_users > 0), profile_manifest TEXT,
    prelude TEXT NOT NULL DEFAULT '', postlude TEXT NOT NULL DEFAULT '', close_reason TEXT,
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0 OR (version = 0 AND close_reason IS NOT NULL AND title = '' AND notes = '' AND group_id IS NULL AND begin_at IS NULL AND end_at IS NULL AND time_limit_ms IS NULL AND deadline_at IS NULL AND max_users IS NULL AND profile_manifest IS NULL AND prelude = '' AND postlude = '')),
    CHECK (begin_at IS NULL OR end_at IS NULL OR begin_at < end_at)
);
INSERT INTO room_extensions_new(room_id,group_id,title,notes,begin_at,end_at,time_limit_ms,deadline_at,max_users,profile_manifest,prelude,postlude,close_reason,version) SELECT room_id,group_id,title,notes,begin_at,end_at,time_limit_ms,deadline_at,max_users,profile_manifest,prelude,postlude,close_reason,version FROM room_extensions;
DROP TABLE room_extensions;
ALTER TABLE room_extensions_new RENAME TO room_extensions;
CREATE INDEX room_extensions_group_idx ON room_extensions(group_id,room_id);
CREATE INDEX room_extensions_deadline_idx ON room_extensions(deadline_at,room_id);

-- +goose Down
CREATE TEMP TABLE classroom_window_rollback_guard (valid INTEGER CHECK(valid=1));
INSERT INTO classroom_window_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM room_extensions WHERE (begin_at IS NULL) <> (end_at IS NULL));
DROP TABLE classroom_window_rollback_guard;
CREATE TABLE room_extensions_new (
    room_id TEXT PRIMARY KEY NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    group_id TEXT REFERENCES room_groups(id), title TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '',
    begin_at TEXT, end_at TEXT, time_limit_ms BIGINT CHECK (time_limit_ms > 0 AND time_limit_ms <= 31536000000),
    deadline_at TEXT, max_users INTEGER CHECK (max_users > 0), profile_manifest TEXT,
    prelude TEXT NOT NULL DEFAULT '', postlude TEXT NOT NULL DEFAULT '', close_reason TEXT,
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0 OR (version = 0 AND close_reason IS NOT NULL AND title = '' AND notes = '' AND group_id IS NULL AND begin_at IS NULL AND end_at IS NULL AND time_limit_ms IS NULL AND deadline_at IS NULL AND max_users IS NULL AND profile_manifest IS NULL AND prelude = '' AND postlude = '')),
    CHECK ((begin_at IS NULL AND end_at IS NULL) OR (begin_at IS NOT NULL AND end_at IS NOT NULL AND begin_at < end_at))
);
INSERT INTO room_extensions_new(room_id,group_id,title,notes,begin_at,end_at,time_limit_ms,deadline_at,max_users,profile_manifest,prelude,postlude,close_reason,version) SELECT room_id,group_id,title,notes,begin_at,end_at,time_limit_ms,deadline_at,max_users,profile_manifest,prelude,postlude,close_reason,version FROM room_extensions;
DROP TABLE room_extensions;
ALTER TABLE room_extensions_new RENAME TO room_extensions;
CREATE INDEX room_extensions_group_idx ON room_extensions(group_id,room_id);
CREATE INDEX room_extensions_deadline_idx ON room_extensions(deadline_at,room_id);
