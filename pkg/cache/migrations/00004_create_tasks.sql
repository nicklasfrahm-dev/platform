-- +goose Up

CREATE TABLE tasks (
    id text PRIMARY KEY,
    type text NOT NULL,
    application text NOT NULL,
    phase text NOT NULL,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    data jsonb NOT NULL
);

CREATE INDEX tasks_created_at ON tasks (created_at DESC, id);

-- +goose Down

DROP TABLE tasks;
