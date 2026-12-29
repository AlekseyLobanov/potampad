-- +goose Up
CREATE TABLE group_review_orders (
    id TEXT PRIMARY KEY NOT NULL,
    group_id TEXT NOT NULL REFERENCES room_groups(id) ON DELETE CASCADE,
    binding TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    initial_count INTEGER NOT NULL,
    room_ids TEXT NOT NULL
);
CREATE INDEX group_review_orders_group_idx ON group_review_orders(group_id,expires_at,id);
CREATE INDEX group_review_orders_expiry_idx ON group_review_orders(expires_at);

-- +goose Down
DROP TABLE group_review_orders;
