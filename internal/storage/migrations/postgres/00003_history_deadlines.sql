-- +goose Up
ALTER TABLE history_groups ADD COLUMN anchor INTEGER NOT NULL DEFAULT 0;
ALTER TABLE history_groups ADD COLUMN direction INTEGER NOT NULL DEFAULT 0;
ALTER TABLE history_groups ADD COLUMN cutoff_at TIMESTAMPTZ;
ALTER TABLE history_groups ADD COLUMN cutoff_reason TEXT;
CREATE INDEX history_groups_due_idx ON history_groups(cutoff_at) WHERE ended_at IS NULL;

-- +goose Down
DROP INDEX history_groups_due_idx;
ALTER TABLE history_groups DROP COLUMN cutoff_reason;
ALTER TABLE history_groups DROP COLUMN cutoff_at;
ALTER TABLE history_groups DROP COLUMN direction;
ALTER TABLE history_groups DROP COLUMN anchor;
