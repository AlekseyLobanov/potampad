-- +goose Up
-- Durable origin survives revocation, expiry and later session cleanup.
ALTER TABLE participants ADD COLUMN delegated_only INTEGER NOT NULL DEFAULT 0;
UPDATE participants SET delegated_only=TRUE WHERE EXISTS (SELECT 1 FROM sessions s WHERE s.participant_id=participants.id AND s.room_id=participants.room_id AND s.delegated=TRUE) AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.participant_id=participants.id AND s.room_id=participants.room_id AND s.delegated=FALSE);
ALTER TABLE operations ADD COLUMN kind TEXT NOT NULL DEFAULT 'creation' CHECK(kind IN ('creation','group_action','group_delete'));
ALTER TABLE operations ADD COLUMN actor_kind TEXT;
ALTER TABLE operations ADD COLUMN actor_id TEXT;
ALTER TABLE operations ADD COLUMN action_json TEXT;
ALTER TABLE operations ADD COLUMN gone INTEGER NOT NULL DEFAULT 0 CHECK(gone IN (0,1));
CREATE TABLE operation_items_next (
 operation_id UUID NOT NULL REFERENCES operations(id) ON DELETE CASCADE,
 room_id UUID NOT NULL,
 status TEXT NOT NULL, code TEXT, version BIGINT, snapshot_version BIGINT, PRIMARY KEY(operation_id,room_id)
);
INSERT INTO operation_items_next(operation_id,room_id,status,code,version,snapshot_version) SELECT operation_id,room_id,status,code,version,version FROM operation_items;
DROP TABLE operation_items;
ALTER TABLE operation_items_next RENAME TO operation_items;
CREATE INDEX operation_items_room_idx ON operation_items(room_id,operation_id);
CREATE INDEX operations_pending_actions_idx ON operations(kind,state,created_at,id);

-- +goose Down
CREATE TEMP TABLE operation_identity_rollback_guard (valid INTEGER CHECK(valid=1));
INSERT INTO operation_identity_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM operation_items i LEFT JOIN rooms r ON r.id=i.room_id WHERE r.id IS NULL);
INSERT INTO operation_identity_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM operations WHERE kind<>'creation' OR gone<>0);
INSERT INTO operation_identity_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM participants p WHERE p.delegated_only=TRUE AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.room_id=p.room_id AND s.participant_id=p.id AND s.delegated=TRUE));
DROP TABLE operation_identity_rollback_guard;
DROP INDEX operations_pending_actions_idx;
CREATE TABLE operation_items_next (
 operation_id UUID NOT NULL REFERENCES operations(id) ON DELETE CASCADE,
 room_id UUID NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
 status TEXT NOT NULL, code TEXT, version BIGINT, PRIMARY KEY(operation_id,room_id)
);
INSERT INTO operation_items_next(operation_id,room_id,status,code,version) SELECT operation_id,room_id,status,code,version FROM operation_items;
DROP TABLE operation_items;
ALTER TABLE operation_items_next RENAME TO operation_items;
CREATE INDEX operation_items_room_idx ON operation_items(room_id,operation_id);
ALTER TABLE operations DROP COLUMN kind;
ALTER TABLE operations DROP COLUMN actor_kind;
ALTER TABLE operations DROP COLUMN actor_id;
ALTER TABLE operations DROP COLUMN action_json;
ALTER TABLE operations DROP COLUMN gone;
ALTER TABLE participants DROP COLUMN delegated_only;
