-- +goose Up
ALTER TABLE room_extensions DROP CONSTRAINT room_extensions_check;
ALTER TABLE room_extensions ADD CONSTRAINT room_extensions_check CHECK (begin_at IS NULL OR end_at IS NULL OR begin_at < end_at);

-- +goose Down
CREATE TEMP TABLE classroom_window_rollback_guard (valid INTEGER CHECK(valid=1));
INSERT INTO classroom_window_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM room_extensions WHERE (begin_at IS NULL) <> (end_at IS NULL));
DROP TABLE classroom_window_rollback_guard;
ALTER TABLE room_extensions DROP CONSTRAINT room_extensions_check;
ALTER TABLE room_extensions ADD CONSTRAINT room_extensions_check CHECK ((begin_at IS NULL AND end_at IS NULL) OR (begin_at IS NOT NULL AND end_at IS NOT NULL AND begin_at < end_at));
