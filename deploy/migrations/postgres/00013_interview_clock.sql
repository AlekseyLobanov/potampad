-- +goose Up
ALTER TABLE rooms ADD COLUMN interview_started_at TIMESTAMPTZ;
UPDATE rooms
SET interview_started_at = (
    SELECT MIN(p.joined_at) FROM participants p
    WHERE p.room_id = rooms.id AND p.role = 'participant'
);

-- +goose Down
ALTER TABLE rooms DROP COLUMN interview_started_at;
