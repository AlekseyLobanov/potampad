-- +goose Up
-- Durable origin survives revocation, expiry and later session cleanup.
ALTER TABLE participants ADD COLUMN delegated_only BOOLEAN NOT NULL DEFAULT FALSE;
UPDATE participants SET delegated_only=TRUE WHERE EXISTS (SELECT 1 FROM sessions s WHERE s.participant_id=participants.id AND s.room_id=participants.room_id AND s.delegated=TRUE) AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.participant_id=participants.id AND s.room_id=participants.room_id AND s.delegated=FALSE);
ALTER TABLE operations ADD COLUMN kind TEXT NOT NULL DEFAULT 'creation' CHECK(kind IN ('creation','group_action','group_delete'));
ALTER TABLE operations ADD COLUMN actor_kind TEXT;
ALTER TABLE operations ADD COLUMN actor_id TEXT;
ALTER TABLE operations ADD COLUMN action_json TEXT;
ALTER TABLE operations ADD COLUMN gone INTEGER NOT NULL DEFAULT 0 CHECK(gone IN (0,1));
ALTER TABLE operation_items DROP CONSTRAINT operation_items_room_id_fkey;
ALTER TABLE operation_items ADD COLUMN snapshot_version BIGINT;
CREATE INDEX operations_pending_actions_idx ON operations(kind,state,created_at,id);

-- +goose Down
CREATE TEMP TABLE operation_identity_rollback_guard (valid INTEGER CHECK(valid=1));
INSERT INTO operation_identity_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM operation_items i LEFT JOIN rooms r ON r.id=i.room_id WHERE r.id IS NULL);
INSERT INTO operation_identity_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM operations WHERE kind<>'creation' OR gone<>0);
INSERT INTO operation_identity_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM participants p WHERE p.delegated_only=TRUE AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.room_id=p.room_id AND s.participant_id=p.id AND s.delegated=TRUE));
DROP TABLE operation_identity_rollback_guard;
DROP INDEX operations_pending_actions_idx;
ALTER TABLE operation_items DROP COLUMN snapshot_version;
ALTER TABLE operation_items ADD CONSTRAINT operation_items_room_id_fkey FOREIGN KEY(room_id) REFERENCES rooms(id) ON DELETE CASCADE;
ALTER TABLE operations DROP COLUMN kind;
ALTER TABLE operations DROP COLUMN actor_kind;
ALTER TABLE operations DROP COLUMN actor_id;
ALTER TABLE operations DROP COLUMN action_json;
ALTER TABLE operations DROP COLUMN gone;
ALTER TABLE participants DROP COLUMN delegated_only;
