-- +goose Up
ALTER TABLE clients DROP CONSTRAINT clients_protocol_version_check;
ALTER TABLE clients ADD CONSTRAINT clients_protocol_version_check CHECK (protocol_version IN (1,2,3));

-- +goose Down
ALTER TABLE clients DROP CONSTRAINT clients_protocol_version_check;
ALTER TABLE clients ADD CONSTRAINT clients_protocol_version_check CHECK (protocol_version IN (1,2));
