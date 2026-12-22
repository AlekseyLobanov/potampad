-- +goose Up
ALTER TABLE rooms ADD COLUMN admission_locked BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE rooms ADD COLUMN review_seq BIGINT NOT NULL DEFAULT 0;
ALTER TABLE history_groups ADD COLUMN sealed_review_seq BIGINT;

-- +goose Down
ALTER TABLE history_groups DROP COLUMN sealed_review_seq;
ALTER TABLE rooms DROP COLUMN review_seq;
ALTER TABLE rooms DROP COLUMN admission_locked;
