-- +goose Up
DROP INDEX room_events_time_idx;

-- +goose Down
CREATE INDEX room_events_time_idx ON room_events(room_id,recorded_at,seq);
