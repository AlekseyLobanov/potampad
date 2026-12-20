-- +goose Up
CREATE TABLE room_execution (
    room_id UUID PRIMARY KEY NOT NULL REFERENCES rooms(id),
    enabled BOOLEAN NOT NULL
);
CREATE TABLE execution_runs (
    room_id UUID NOT NULL REFERENCES rooms(id),
    id UUID NOT NULL,
    participant_id UUID NOT NULL,
    client_id UUID NOT NULL,
    session_id UUID NOT NULL,
    revision BIGINT NOT NULL CHECK (revision >= 0),
    language TEXT NOT NULL CHECK (language IN ('go','python')),
    started_at TIMESTAMPTZ NOT NULL,
    deadline TIMESTAMPTZ NOT NULL,
    start_seq BIGINT NOT NULL,
    finish_seq BIGINT,
    status TEXT CHECK (status IN ('completed','error','timed_out','output_limit','stopped','interrupted')),
    finish_digest BYTEA NOT NULL,
    PRIMARY KEY (room_id,id),
    UNIQUE (room_id,start_seq),
    FOREIGN KEY (room_id,participant_id) REFERENCES participants(room_id,id),
    FOREIGN KEY (room_id,client_id) REFERENCES clients(room_id,id),
    FOREIGN KEY (session_id) REFERENCES sessions(id),
    FOREIGN KEY (room_id,start_seq) REFERENCES room_events(room_id,seq),
    FOREIGN KEY (room_id,finish_seq) REFERENCES room_events(room_id,seq),
    CHECK ((status IS NULL) = (finish_seq IS NULL))
);
CREATE UNIQUE INDEX execution_runs_one_active_idx ON execution_runs(room_id) WHERE finish_seq IS NULL;
CREATE INDEX execution_runs_deadline_idx ON execution_runs(deadline) WHERE finish_seq IS NULL;
CREATE INDEX execution_runs_history_idx ON execution_runs(room_id,revision,start_seq);
CREATE INDEX room_events_language_idx ON room_events(room_id,seq)
    WHERE event_type IN ('room.created','document.language_changed');

CREATE TABLE execution_commands (
    room_id UUID NOT NULL REFERENCES rooms(id),
    client_id UUID NOT NULL,
    request_id UUID NOT NULL,
    session_id UUID NOT NULL REFERENCES sessions(id),
    fingerprint BYTEA NOT NULL,
    reply TEXT NOT NULL,
    PRIMARY KEY (room_id, client_id, request_id),
    FOREIGN KEY (room_id,client_id) REFERENCES clients(room_id,id)
);

-- +goose Down
DROP TABLE execution_commands;
DROP INDEX room_events_language_idx;
DROP TABLE execution_runs;
DROP TABLE room_execution;
