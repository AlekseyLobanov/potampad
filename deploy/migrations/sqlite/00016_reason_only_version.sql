-- +goose Up
CREATE TEMP TABLE classroom_extension_versions AS SELECT room_id,version FROM room_extensions;
ALTER TABLE room_extensions DROP COLUMN version;
ALTER TABLE room_extensions ADD COLUMN version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0 OR (version = 0 AND close_reason IS NOT NULL AND title = '' AND notes = '' AND group_id IS NULL AND begin_at IS NULL AND end_at IS NULL AND time_limit_ms IS NULL AND deadline_at IS NULL AND max_users IS NULL AND profile_manifest IS NULL AND prelude = '' AND postlude = ''));
UPDATE room_extensions SET version=(SELECT version FROM classroom_extension_versions WHERE room_id=room_extensions.room_id);
DROP TABLE classroom_extension_versions;

-- +goose Down
CREATE TEMP TABLE classroom_version_rollback_guard (valid INTEGER CHECK(valid=1));
INSERT INTO classroom_version_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM room_extensions WHERE version=0);
DROP TABLE classroom_version_rollback_guard;
CREATE TEMP TABLE classroom_extension_versions AS SELECT room_id,version FROM room_extensions;
ALTER TABLE room_extensions DROP COLUMN version;
ALTER TABLE room_extensions ADD COLUMN version BIGINT NOT NULL DEFAULT 1 CHECK(version>0);
UPDATE room_extensions SET version=(SELECT version FROM classroom_extension_versions WHERE room_id=room_extensions.room_id);
DROP TABLE classroom_extension_versions;
