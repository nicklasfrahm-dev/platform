-- Resources are stored as JSON in the order they were built.

-- +goose Up

-- cache_state holds the revision every table was last filled from.
CREATE TABLE cache_state (
    kind text PRIMARY KEY,
    revision text NOT NULL,
    committed_at timestamptz NOT NULL,
    refreshed_at timestamptz NOT NULL
);

CREATE TABLE services (
    name text PRIMARY KEY,
    ordinal integer NOT NULL,
    data jsonb NOT NULL
);

CREATE TABLE instances (
    service text NOT NULL,
    name text NOT NULL,
    ordinal integer NOT NULL,
    data jsonb NOT NULL,
    PRIMARY KEY (service, name)
);

CREATE TABLE charts (
    name text PRIMARY KEY,
    ordinal integer NOT NULL,
    data jsonb NOT NULL
);

CREATE TABLE clusters (
    name text PRIMARY KEY,
    ordinal integer NOT NULL,
    data jsonb NOT NULL
);

CREATE TABLE machines (
    name text PRIMARY KEY,
    ordinal integer NOT NULL,
    data jsonb NOT NULL
);

-- +goose Down

DROP TABLE machines;
DROP TABLE clusters;
DROP TABLE charts;
DROP TABLE instances;
DROP TABLE services;
DROP TABLE cache_state;
