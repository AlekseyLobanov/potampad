-- +goose Up
ALTER TABLE room_extensions DROP CONSTRAINT room_extensions_version_check;
ALTER TABLE room_extensions ADD CONSTRAINT room_extensions_version_check CHECK (version > 0 OR (version = 0 AND close_reason IS NOT NULL AND title = '' AND notes = '' AND group_id IS NULL AND begin_at IS NULL AND end_at IS NULL AND time_limit_ms IS NULL AND deadline_at IS NULL AND max_users IS NULL AND profile_manifest IS NULL AND prelude = '' AND postlude = ''));

-- +goose Down
ALTER TABLE room_extensions DROP CONSTRAINT room_extensions_version_check;
ALTER TABLE room_extensions ADD CONSTRAINT room_extensions_version_check CHECK (version > 0);
