-- +goose Up
LOCK TABLE edit_batches IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM edit_batches b
        LEFT JOIN room_events e ON e.room_id=b.room_id AND e.seq=b.event_seq
        WHERE e.event_type IS DISTINCT FROM 'edit.accepted'
           OR jsonb_typeof(b.updates) IS DISTINCT FROM 'array'
           OR (e.payload->'updates') IS DISTINCT FROM b.updates
    ) THEN
        RAISE EXCEPTION 'matching_edit_updates: stored edit updates differ from the journal';
    END IF;
END;
$$;
-- +goose StatementEnd
ALTER TABLE edit_batches DROP COLUMN updates;

-- +goose Down
ALTER TABLE edit_batches ADD COLUMN updates JSONB;
UPDATE edit_batches b SET updates=e.payload->'updates'
FROM room_events e
WHERE e.room_id=b.room_id AND e.seq=b.event_seq AND e.event_type='edit.accepted'
  AND jsonb_typeof(e.payload->'updates')='array';
ALTER TABLE edit_batches ALTER COLUMN updates SET NOT NULL;
