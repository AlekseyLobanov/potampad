-- +goose Up
ALTER TABLE sessions ADD COLUMN delegated BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE sessions DROP COLUMN delegated;
