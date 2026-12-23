-- +goose Up
CREATE TEMP TABLE classroom_client_versions AS SELECT id,protocol_version FROM clients;
ALTER TABLE clients DROP COLUMN protocol_version;
ALTER TABLE clients ADD COLUMN protocol_version INTEGER NOT NULL DEFAULT 1 CHECK (protocol_version IN (1,2,3));
UPDATE clients SET protocol_version=(SELECT protocol_version FROM classroom_client_versions WHERE id=clients.id);
DROP TABLE classroom_client_versions;

-- +goose Down
CREATE TEMP TABLE classroom_protocol_rollback_guard (valid INTEGER CHECK (valid=1));
INSERT INTO classroom_protocol_rollback_guard SELECT 0 WHERE EXISTS (SELECT 1 FROM clients WHERE protocol_version=3);
DROP TABLE classroom_protocol_rollback_guard;
CREATE TEMP TABLE classroom_client_versions AS SELECT id,protocol_version FROM clients;
ALTER TABLE clients DROP COLUMN protocol_version;
ALTER TABLE clients ADD COLUMN protocol_version INTEGER NOT NULL DEFAULT 1 CHECK (protocol_version IN (1,2));
UPDATE clients SET protocol_version=(SELECT protocol_version FROM classroom_client_versions WHERE id=clients.id);
DROP TABLE classroom_client_versions;
