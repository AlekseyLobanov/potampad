-- +goose Up
ALTER TABLE clients ADD COLUMN protocol_version INTEGER NOT NULL DEFAULT 1 CHECK (protocol_version IN (1,2));
ALTER TABLE room_execution ADD COLUMN requires_v2 BOOLEAN NOT NULL DEFAULT FALSE;
UPDATE room_execution SET requires_v2=TRUE WHERE enabled=TRUE OR EXISTS (
    SELECT 1 FROM execution_runs WHERE execution_runs.room_id=room_execution.room_id
);

-- +goose Down
ALTER TABLE room_execution DROP COLUMN requires_v2;
ALTER TABLE clients DROP COLUMN protocol_version;
