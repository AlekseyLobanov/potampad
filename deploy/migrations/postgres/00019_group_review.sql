-- +goose Up
CREATE TABLE group_review_links (
    id UUID PRIMARY KEY NOT NULL,
    group_id UUID NOT NULL REFERENCES room_groups(id) ON DELETE CASCADE,
    digest BYTEA NOT NULL UNIQUE,
    label TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    last_used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    can_close BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX group_review_links_group_idx ON group_review_links(group_id,created_at,id);
CREATE TABLE group_review_sessions (
    id UUID PRIMARY KEY NOT NULL,
    link_id UUID NOT NULL REFERENCES group_review_links(id) ON DELETE CASCADE,
    digest BYTEA NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX group_review_sessions_link_idx ON group_review_sessions(link_id,expires_at);

-- +goose Down
DROP TABLE group_review_sessions;
DROP TABLE group_review_links;
