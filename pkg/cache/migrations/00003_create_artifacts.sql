-- +goose Up

CREATE TABLE artifacts (
    name text PRIMARY KEY,
    ordinal integer NOT NULL,
    data jsonb NOT NULL
);

-- +goose Down

DROP TABLE artifacts;
