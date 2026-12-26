-- +goose Up
ALTER TABLE room_groups ADD COLUMN alias_prefix TEXT;

-- +goose Down
ALTER TABLE room_groups DROP COLUMN alias_prefix;
