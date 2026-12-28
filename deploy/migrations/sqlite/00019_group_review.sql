-- +goose Up
CREATE TABLE group_review_links (
    id TEXT PRIMARY KEY NOT NULL,
    group_id TEXT NOT NULL REFERENCES room_groups(id) ON DELETE CASCADE,
    digest BLOB NOT NULL UNIQUE,
    label TEXT NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    last_used_at TEXT,
    revoked_at TEXT,
    can_close BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX group_review_links_group_idx ON group_review_links(group_id,created_at,id);
CREATE TABLE group_review_sessions (
    id TEXT PRIMARY KEY NOT NULL,
    link_id TEXT NOT NULL REFERENCES group_review_links(id) ON DELETE CASCADE,
    digest BLOB NOT NULL UNIQUE,
    expires_at TEXT NOT NULL
);
CREATE INDEX group_review_sessions_link_idx ON group_review_sessions(link_id,expires_at);

-- +goose Down
DROP TABLE group_review_sessions;
DROP TABLE group_review_links;
